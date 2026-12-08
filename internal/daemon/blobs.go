package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfers"
)

// Blob transfers (ADR-0016 F2, finding #86). The control protocol is JSON
// lines bounded by control.MaxLineBytes, so an archive larger than a few
// hundred kilobytes cannot travel in one call. A client uploads one in
// sequential chunks (blob.upload.*) and a call that takes an archive names
// the upload; a call that produces one leaves it in a download the client
// reads in chunks (blob.download.*). Both live as files in the daemon's
// own transfers directory, which holds nothing else, and are bound to the
// caller that opened them, to a size and a SHA-256, and to an idle time.
const (
	// maxBlobBytes bounds one blob: an export of a sandbox with large
	// volumes, well above any archive that fits the control protocol.
	maxBlobBytes = 64 << 30
	// maxBlobUploads and maxBlobDownloads bound the transfers in flight at
	// once, maxBlobPerCaller those of one caller, so one caller cannot take
	// every place, and maxBlobUploadTotalBytes what the uploads may announce
	// together: a script must not fill the state directory.
	maxBlobUploads          = 4
	maxBlobDownloads        = 4
	maxBlobPerCaller        = 2
	maxBlobUploadTotalBytes = 96 << 30
	// blobMaxIdle drops a transfer nobody touched for this long.
	blobMaxIdle = time.Hour
	// blobFirstReadWithin drops a download nobody started to read this long
	// after it was made: its caller is gone (an export whose client was
	// interrupted while the daemon wrote the archive).
	blobFirstReadWithin = 10 * time.Minute
	// blobUploadPrefix and blobDownloadPrefix name the files of this
	// manager in its directory; the sweep at start removes only the files
	// of the transfers package's prefixes.
	blobUploadPrefix   = transfers.UploadPrefix
	blobDownloadPrefix = transfers.DownloadPrefix
)

// blobs holds the transfers in flight.
type blobs struct {
	mu        sync.Mutex
	dir       string
	uploads   map[string]*blobUpload
	downloads map[string]*blobDownload
	now       func() time.Time
}

type blobUpload struct {
	id, principal, path string
	f                   *os.File
	size, got           int64
	want                string
	h                   hash.Hash
	committed           bool
	// taken is set while a consumer reads the upload: an abort or an
	// expiry then waits for it to give the upload back.
	taken   bool
	touched time.Time
}

type blobDownload struct {
	id, principal, path string
	f                   *os.File
	size                int64
	sha                 string
	touched             time.Time
	// read is set by the first read; until then the download expires
	// after blobFirstReadWithin.
	read bool
	// writing is true until the call that writes it publishes it: it holds
	// its place among the downloads, and nobody can read it yet.
	writing bool
}

// newBlobs returns the manager over dir, which the daemon computes from its
// state directory and uses for nothing else. Files a previous daemon left
// there (it was killed mid transfer) are removed: nothing in the directory
// belongs to a live transfer when the daemon starts.
func newBlobs(dir string) *blobs {
	b := &blobs{dir: dir, uploads: map[string]*blobUpload{}, downloads: map[string]*blobDownload{}, now: time.Now}
	// The sweep reads the directory only once it is known to be a real
	// directory of the runtime account, never through a link.
	if _, err := os.Lstat(dir); err == nil && transfers.Ensure(dir) == nil {
		transfers.Sweep(dir)
	}
	return b
}

// ensureDir makes the transfers directory, the runtime account's alone.
func (b *blobs) ensureDir() error {
	return transfers.Ensure(b.dir)
}

func validSHA(sha string) bool {
	return len(sha) == 64 && strings.Trim(strings.ToLower(sha), "0123456789abcdef") == ""
}

// beginUpload opens an upload after validating what the client announced.
func (b *blobs) beginUpload(principal string, size int64, sha string) (string, error) {
	switch {
	case size <= 0:
		return "", ops.New(ops.CategoryInvalidInput, "the archive size must be positive")
	case size > maxBlobBytes:
		return "", ops.Newf(ops.CategoryInvalidInput, "an archive of %d bytes exceeds the %d byte limit", size, maxBlobBytes)
	case !validSHA(sha):
		return "", ops.New(ops.CategoryInvalidInput, "the archive sha256 must be 64 hex characters")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	mine := 0
	var announced, mineBytes, coming int64
	for _, up := range b.uploads {
		announced += up.size
		// What still arrives, and the spool and the restored volumes of
		// the import that reads it.
		coming += up.size - up.got + 2*up.size
		if up.principal == principal {
			mine++
			mineBytes += up.size
		}
	}
	if mineBytes+size > maxBlobBytes {
		return "", ops.Newf(ops.CategoryPrecondition, "your uploads in flight announce %d bytes together with this one, above the %d byte limit of one caller", mineBytes+size, maxBlobBytes).
			WithRemediation("let your running upload finish, then retry")
	}
	if len(b.uploads) >= maxBlobUploads || mine >= maxBlobPerCaller {
		return "", ops.Newf(ops.CategoryConflict, "%d uploads are already in flight, %d of them yours", len(b.uploads), mine).
			WithRemediation("let them finish or expire (an untouched upload is dropped after an hour), then retry")
	}
	if announced+size > maxBlobUploadTotalBytes {
		return "", ops.Newf(ops.CategoryPrecondition, "the uploads in flight announce %d bytes together with this one, above the %d byte limit", announced+size, maxBlobUploadTotalBytes).
			WithRemediation("let the running upload finish, then retry")
	}
	if err := b.ensureDir(); err != nil {
		return "", err
	}
	// The upload takes its size, the import that reads it spools it once
	// more while it checks it, and the restore writes the volumes before
	// the upload and the spool are removed; the other uploads take theirs.
	if err := transfers.Room(b.dir, 3*size+coming); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(b.dir, blobUploadPrefix+"*")
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "the upload file cannot be created")
	}
	up := &blobUpload{id: uuid.NewString(), principal: principal, path: f.Name(), f: f, size: size,
		want: strings.ToLower(sha), h: sha256.New(), touched: b.now()}
	b.uploads[up.id] = up
	return up.id, nil
}

// chunk appends the next sequential piece. An offset that is not what the
// daemon holds is refused, so a retried or reordered chunk cannot corrupt
// the archive.
func (b *blobs) chunk(principal, id string, offset int64, data []byte) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	up, err := b.uploadLocked(principal, id)
	if err != nil {
		return 0, err
	}
	switch {
	case up.committed:
		return up.got, ops.New(ops.CategoryConflict, "the upload is committed already")
	case len(data) == 0:
		return up.got, ops.New(ops.CategoryInvalidInput, "empty chunk")
	case offset != up.got:
		return up.got, ops.Newf(ops.CategoryConflict, "chunk offset %d does not match the %d bytes received so far", offset, up.got).
			WithRemediation("resend from the offset the daemon reports")
	case up.got+int64(len(data)) > up.size:
		return up.got, ops.Newf(ops.CategoryInvalidInput, "the chunk would exceed the announced size of %d bytes", up.size)
	}
	if _, err := up.f.Write(data); err != nil {
		return up.got, ops.Wrap(ops.CategoryInternal, err, "the upload file cannot be written")
	}
	_, _ = up.h.Write(data)
	up.got += int64(len(data))
	up.touched = b.now()
	return up.got, nil
}

// commit checks that the upload is whole and is what the client announced.
// A corrupt upload is removed; an incomplete one stays open.
func (b *blobs) commit(principal, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	up, err := b.uploadLocked(principal, id)
	if err != nil {
		return err
	}
	if up.committed {
		return nil
	}
	if up.got != up.size {
		return ops.Newf(ops.CategoryPrecondition, "the upload is incomplete: %d of %d bytes received", up.got, up.size).
			WithRemediation("send the remaining chunks before committing")
	}
	if got := hex.EncodeToString(up.h.Sum(nil)); got != up.want {
		delete(b.uploads, id)
		up.discard()
		return ops.New(ops.CategoryInvalidInput, "the archive's sha256 does not match what the client announced; the transfer is corrupt").
			WithRemediation("send the archive again")
	}
	if err := up.f.Sync(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "the upload file cannot be synced")
	}
	up.committed = true
	up.touched = b.now()
	return nil
}

// take hands the committed upload id to a consumer as a reader from its
// start. done gives it back: with consume the upload is removed, otherwise
// it stays for another call (a dry run before the import).
func (b *blobs) take(principal, id string) (r io.Reader, done func(consume bool), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	up, err := b.uploadLocked(principal, id)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case !up.committed:
		return nil, nil, ops.New(ops.CategoryPrecondition, "the upload is not committed").
			WithRemediation("commit the upload once every chunk is sent")
	case up.taken:
		return nil, nil, ops.New(ops.CategoryConflict, "the upload is in use by another call")
	}
	up.taken = true
	return io.NewSectionReader(up.f, 0, up.size), func(consume bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		up.taken = false
		up.touched = b.now()
		if consume {
			delete(b.uploads, id)
			up.discard()
		}
	}, nil
}

// abortUpload drops an upload.
func (b *blobs) abortUpload(principal, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	up, err := b.uploadLocked(principal, id)
	if err != nil {
		return err
	}
	if up.taken {
		return ops.New(ops.CategoryConflict, "the upload is in use by another call")
	}
	delete(b.uploads, id)
	up.discard()
	return nil
}

// newDownload makes a file for a call to write a blob into. publish turns
// it into a download the caller reads; drop removes it when the call
// fails.
func (b *blobs) newDownload(principal string) (w io.Writer, publish func() (controlapi.BlobDownload, error), drop func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	mine := 0
	for _, dl := range b.downloads {
		if dl.principal == principal {
			mine++
		}
	}
	if len(b.downloads) >= maxBlobDownloads || mine >= maxBlobPerCaller {
		return nil, nil, nil, ops.Newf(ops.CategoryConflict, "%d downloads are already in flight, %d of them yours", len(b.downloads), mine).
			WithRemediation("let them finish or expire (an untouched download is dropped after an hour, one never read after ten minutes), then retry")
	}
	if err := b.ensureDir(); err != nil {
		return nil, nil, nil, err
	}
	if err := transfers.Room(b.dir, 0); err != nil {
		return nil, nil, nil, err
	}
	f, err := os.CreateTemp(b.dir, blobDownloadPrefix+"*")
	if err != nil {
		return nil, nil, nil, ops.Wrap(ops.CategoryInternal, err, "the download file cannot be created")
	}
	dl := &blobDownload{id: uuid.NewString(), principal: principal, path: f.Name(), f: f, writing: true}
	h := sha256.New()
	b.downloads[dl.id] = dl
	counting := &countingWriter{w: &transfers.RoomWriter{W: io.MultiWriter(f, h), Dir: b.dir, Every: transfers.CheckEvery}, limit: maxBlobBytes}
	drop = func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.downloads, dl.id)
		dl.discard()
	}
	publish = func() (controlapi.BlobDownload, error) {
		if err := f.Sync(); err != nil {
			drop()
			return controlapi.BlobDownload{}, ops.Wrap(ops.CategoryInternal, err, "the download file cannot be synced")
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.downloads[dl.id] != dl {
			// The daemon stopped meanwhile and removed it.
			return controlapi.BlobDownload{}, ops.New(ops.CategoryPrecondition, "the daemon is stopping; the export was dropped")
		}
		if counting.n == 0 {
			// Nothing was written: a repeated request the journal answered
			// without running the export again. An empty download would
			// pass every check of the client as an empty archive.
			delete(b.downloads, dl.id)
			dl.discard()
			return controlapi.BlobDownload{}, ops.New(ops.CategoryPrecondition, "the export wrote no archive; the request was answered from the journal of an earlier one").
				WithRemediation("run the export again")
		}
		dl.size, dl.sha, dl.touched, dl.writing = counting.n, hex.EncodeToString(h.Sum(nil)), b.now(), false
		return controlapi.BlobDownload{DownloadID: dl.id, Size: dl.size, SHA256: dl.sha, ChunkBytes: controlapi.BlobChunkBytes}, nil
	}
	return counting, publish, drop, nil
}

// read returns up to controlapi.BlobChunkBytes of a download from offset.
func (b *blobs) read(principal, id string, offset int64) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	dl, err := b.downloadLocked(principal, id)
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset > dl.size {
		return nil, ops.Newf(ops.CategoryInvalidInput, "offset %d is outside the %d bytes of the download", offset, dl.size)
	}
	n := min(int64(controlapi.BlobChunkBytes), dl.size-offset)
	buf := make([]byte, n)
	if _, err := dl.f.ReadAt(buf, offset); err != nil && err != io.EOF {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the download file cannot be read")
	}
	dl.touched, dl.read = b.now(), true
	return buf, nil
}

// endDownload removes a download.
func (b *blobs) endDownload(principal, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	dl, err := b.downloadLocked(principal, id)
	if err != nil {
		return err
	}
	delete(b.downloads, id)
	dl.discard()
	return nil
}

// closeAll removes every transfer; called when the daemon stops.
func (b *blobs) closeAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, up := range b.uploads {
		up.discard()
		delete(b.uploads, id)
	}
	for id, dl := range b.downloads {
		dl.discard()
		delete(b.downloads, id)
	}
}

func (b *blobs) uploadLocked(principal, id string) (*blobUpload, error) {
	up, ok := b.uploads[id]
	if !ok {
		return nil, ops.New(ops.CategoryNotFound, "no such upload; it was never opened, already used, or expired").
			WithRemediation("send the archive again")
	}
	if up.principal != principal {
		return nil, ops.New(ops.CategoryUnauthorized, "this upload belongs to another caller")
	}
	return up, nil
}

func (b *blobs) downloadLocked(principal, id string) (*blobDownload, error) {
	dl, ok := b.downloads[id]
	if !ok || dl.writing {
		return nil, ops.New(ops.CategoryNotFound, "no such download; it was never made, already ended, or expired").
			WithRemediation("run the export again")
	}
	if dl.principal != principal {
		return nil, ops.New(ops.CategoryUnauthorized, "this download belongs to another caller")
	}
	return dl, nil
}

// expireLocked drops transfers nobody touched for blobMaxIdle; an upload a
// consumer is reading is left alone.
func (b *blobs) expireLocked() {
	cutoff := b.now().Add(-blobMaxIdle)
	for id, up := range b.uploads {
		if !up.taken && up.touched.Before(cutoff) {
			up.discard()
			delete(b.uploads, id)
		}
	}
	unread := b.now().Add(-blobFirstReadWithin)
	for id, dl := range b.downloads {
		if !dl.writing && (dl.touched.Before(cutoff) || !dl.read && dl.touched.Before(unread)) {
			dl.discard()
			delete(b.downloads, id)
		}
	}
}

func (up *blobUpload) discard() {
	if up.f != nil {
		_ = up.f.Close()
		up.f = nil
	}
	if up.path != "" {
		_ = os.Remove(filepath.Clean(up.path))
		up.path = ""
	}
}

func (dl *blobDownload) discard() {
	if dl.f != nil {
		_ = dl.f.Close()
		dl.f = nil
	}
	if dl.path != "" {
		_ = os.Remove(filepath.Clean(dl.path))
		dl.path = ""
	}
}

// inlineArchiveBytes bounds an archive in the result of an export for a
// client from before the blob transfers: the result travels in one line
// of control.MaxLineBytes, as base64, beside the manifest.
const inlineArchiveBytes = control.MaxLineBytes/4*3 - 64<<10

// countingWriter counts what passes through it and refuses to write past
// limit, so that an archive too large for a download stops while it is
// written instead of filling the state directory first.
type countingWriter struct {
	w     io.Writer
	n     int64
	limit int64
	// inline marks the archive of a result for an older client.
	inline bool
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if c.n+int64(len(p)) > c.limit {
		if c.inline {
			return 0, ops.Newf(ops.CategoryPrecondition, "the archive exceeds the %d bytes one call carries", c.limit).
				WithRemediation("use a smith of the same build as this smithd, which reads the archive in chunks")
		}
		return 0, ops.Newf(ops.CategoryPrecondition, "the archive exceeds the %d byte limit of a download", c.limit)
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
