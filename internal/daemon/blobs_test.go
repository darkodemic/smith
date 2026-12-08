package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfers"
)

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// entries lists the files of dir.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

// TestAnUploadArrivesWholeOrNotAtAll: chunks in order only, the size and
// checksum announced, the caller who opened it; a dry run leaves it, an
// import uses it up.
func TestAnUploadArrivesWholeOrNotAtAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	b := newBlobs(dir)
	data := []byte(strings.Repeat("archive ", 1000))
	if _, err := b.beginUpload("me", 0, shaOf(data)); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an empty upload = %v", err)
	}
	if _, err := b.beginUpload("me", int64(len(data)), "nope"); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a bad checksum = %v", err)
	}
	if _, err := b.beginUpload("me", maxBlobBytes+1, shaOf(data)); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("an upload above the limit = %v", err)
	}
	id, err := b.beginUpload("me", int64(len(data)), shaOf(data))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the transfers directory = %v, %v", info, err)
	}
	if _, err := b.chunk("someone else", id, 0, data[:10]); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("a chunk of another caller = %v", err)
	}
	if _, err := b.chunk("me", id, 5, data[:10]); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a chunk at the wrong offset = %v", err)
	}
	if got, err := b.chunk("me", id, 0, data[:100]); err != nil || got != 100 {
		t.Fatalf("a first chunk = %d, %v", got, err)
	}
	if err := b.commit("me", id); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a commit of an incomplete upload = %v", err)
	}
	if _, _, err := b.take("me", id); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("an upload taken before its commit = %v", err)
	}
	if _, err := b.chunk("me", id, 100, append(append([]byte{}, data[100:]...), 'x')); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a chunk beyond the size = %v", err)
	}
	if _, err := b.chunk("me", id, 100, data[100:]); err != nil {
		t.Fatal(err)
	}
	if err := b.commit("me", id); err != nil {
		t.Fatal(err)
	}
	if _, err := b.chunk("me", id, int64(len(data)), []byte("x")); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a chunk after the commit = %v", err)
	}

	// A dry run reads it and leaves it; while it is read nobody else may
	// take or abort it; an import uses it up.
	r, done, err := b.take("me", id)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.take("me", id); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an upload taken twice = %v", err)
	}
	if err := b.abortUpload("me", id); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an abort of an upload in use = %v", err)
	}
	if got, _ := io.ReadAll(r); string(got) != string(data) {
		t.Fatal("the upload reads back as something else")
	}
	done(false)
	r, done, err = b.take("me", id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); string(got) != string(data) {
		t.Fatal("the upload reads back as something else the second time")
	}
	done(true)
	if _, _, err := b.take("me", id); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("an upload used up = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("files left = %v", left)
	}

	// A corrupt upload is removed at its commit.
	id, err = b.beginUpload("me", int64(len(data)), shaOf([]byte("something else")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.chunk("me", id, 0, data); err != nil {
		t.Fatal(err)
	}
	if err := b.commit("me", id); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a corrupt upload = %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("a corrupt upload left %v", left)
	}
}

// TestTransfersAreBounded: at most so many in flight, so many of one
// caller, and one nobody touched for an hour is dropped with its file.
func TestTransfersAreBounded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	b := newBlobs(dir)
	now := time.Now()
	b.now = func() time.Time { return now }
	sum := shaOf([]byte("x"))
	for range maxBlobPerCaller {
		if _, err := b.beginUpload("me", 1, sum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.beginUpload("me", 1, sum); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an upload above the count of one caller = %v", err)
	}
	for range maxBlobUploads - maxBlobPerCaller {
		if _, err := b.beginUpload("other", 1, sum); err != nil {
			t.Fatalf("an upload of another caller = %v", err)
		}
	}
	if _, err := b.beginUpload("third", 1, sum); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("an upload above the count = %v", err)
	}
	for range maxBlobPerCaller {
		if _, _, _, err := b.newDownload("me"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := b.newDownload("me"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a download above the count of one caller = %v", err)
	}
	for range maxBlobDownloads - maxBlobPerCaller {
		if _, _, _, err := b.newDownload("other"); err != nil {
			t.Fatalf("a download of another caller = %v", err)
		}
	}
	if _, _, _, err := b.newDownload("third"); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("a download above the count = %v", err)
	}
	// Downloads still being written are not expired; uploads are.
	now = now.Add(blobMaxIdle + time.Minute)
	if _, err := b.beginUpload("me", 1, sum); err != nil {
		t.Fatalf("an upload after the others expired = %v", err)
	}
	if left := entries(t, dir); len(left) != maxBlobDownloads+1 {
		t.Fatalf("after the expiry the directory holds %v", left)
	}
	b.closeAll()
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("after closeAll the directory holds %v", left)
	}

	// The total announced is bounded too, below what the count would
	// allow, on a disk that has room for it.
	saved := transfers.FreeOf
	transfers.FreeOf = func(string) (int64, error) { return 1 << 40, nil }
	t.Cleanup(func() { transfers.FreeOf = saved })
	if _, err := b.beginUpload("me", maxBlobBytes, sum); err != nil {
		t.Fatal(err)
	}
	if _, err := b.beginUpload("other", maxBlobUploadTotalBytes-maxBlobBytes+1, sum); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("uploads above the total = %v", err)
	}
	// One caller announces at most one blob's limit, so another always
	// has the rest of the total.
	if _, err := b.beginUpload("me", 1, sum); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "one caller") {
		t.Fatalf("uploads of one caller above its limit = %v", err)
	}
	if _, err := b.beginUpload("other", maxBlobUploadTotalBytes-maxBlobBytes, sum); err != nil {
		t.Fatalf("an upload of another caller beside them = %v", err)
	}
	b.closeAll()
}

// TestATransferLeavesRoomForTheRegistry: an upload needs twice its size
// (the import spools it once more) plus what the uploads in flight still
// bring, and a download stops when the disk runs short.
func TestATransferLeavesRoomForTheRegistry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	b := newBlobs(dir)
	free := int64(transfers.Reserve + 100)
	saved := transfers.FreeOf
	transfers.FreeOf = func(string) (int64, error) { return free, nil }
	t.Cleanup(func() { transfers.FreeOf = saved })
	sum := shaOf([]byte("x"))
	// An upload needs its size, the spool of its import and the restored
	// volumes: three times its size.
	if _, err := b.beginUpload("me", 34, sum); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("an upload whose import would not fit = %v", err)
	}
	id, err := b.beginUpload("me", 33, sum)
	if err != nil {
		t.Fatal(err)
	}
	// The first still brings 33 and its import 66; one more byte with its
	// import does not fit beside them.
	if _, err := b.beginUpload("me", 1, sum); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("an upload beside one still arriving = %v", err)
	}
	if _, err := b.chunk("me", id, 0, make([]byte, 33)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.beginUpload("me", 1, sum); err != nil {
		t.Fatalf("an upload once the first arrived = %v", err)
	}
	b.closeAll()

	free = transfers.Reserve - 1
	if _, _, _, err := b.newDownload("me"); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("a download on a full disk = %v", err)
	}
	free = transfers.Reserve + transfers.CheckEvery + 10
	w, _, drop, err := b.newDownload("me")
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if _, err := w.Write(make([]byte, transfers.CheckEvery)); err != nil {
		t.Fatal(err)
	}
	free = transfers.Reserve + transfers.CheckEvery - 1
	if _, err := w.Write([]byte("more")); ops.CodeOf(err) != "TRANSFER_NO_SPACE" {
		t.Fatalf("a download past the room = %v", err)
	}
}

// TestADownloadNobodyReadsIsDroppedSoon: the client of an export that was
// interrupted while the daemon wrote the archive never reads it; its place
// and its file go after blobFirstReadWithin, not after an hour. One the
// client reads lives by the hour.
func TestADownloadNobodyReadsIsDroppedSoon(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	b := newBlobs(dir)
	now := time.Now()
	b.now = func() time.Time { return now }
	publishOne := func() controlapi.BlobDownload {
		w, publish, _, err := b.newDownload("me")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("archive")); err != nil {
			t.Fatal(err)
		}
		dl, err := publish()
		if err != nil {
			t.Fatal(err)
		}
		return dl
	}
	unread, read := publishOne(), publishOne()
	if _, err := b.read("me", read.DownloadID, 0); err != nil {
		t.Fatal(err)
	}
	now = now.Add(blobFirstReadWithin + time.Second)
	if _, err := b.read("me", unread.DownloadID, 0); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a download nobody read = %v", err)
	}
	if _, err := b.read("me", read.DownloadID, 0); err != nil {
		t.Fatalf("a download being read = %v", err)
	}
	if left := entries(t, dir); len(left) != 1 {
		t.Fatalf("the directory holds %v", left)
	}
	b.closeAll()
}

// TestADownloadIsReadInChunksAndEnded: what a call wrote is published with
// its size and checksum, read in chunks by the caller only, and removed at
// its end; one whose call failed is dropped.
func TestADownloadIsReadInChunksAndEnded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	b := newBlobs(dir)
	data := []byte(strings.Repeat("0123456789", controlapi.BlobChunkBytes/10+77))
	w, publish, _, err := b.newDownload("me")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	dl, err := publish()
	if err != nil || dl.Size != int64(len(data)) || dl.SHA256 != shaOf(data) || dl.ChunkBytes != controlapi.BlobChunkBytes {
		t.Fatalf("the download = %+v, %v", dl, err)
	}
	if _, err := b.read("someone else", dl.DownloadID, 0); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("a read of another caller = %v", err)
	}
	if _, err := b.read("me", dl.DownloadID, dl.Size+1); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a read beyond the end = %v", err)
	}
	var got []byte
	for int64(len(got)) < dl.Size {
		chunk, err := b.read("me", dl.DownloadID, int64(len(got)))
		if err != nil || len(chunk) == 0 || len(chunk) > controlapi.BlobChunkBytes {
			t.Fatalf("a chunk at %d = %d bytes, %v", len(got), len(chunk), err)
		}
		got = append(got, chunk...)
	}
	if string(got) != string(data) {
		t.Fatal("the download reads back as something else")
	}
	if err := b.endDownload("someone else", dl.DownloadID); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("an end of another caller = %v", err)
	}
	if err := b.endDownload("me", dl.DownloadID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.read("me", dl.DownloadID, 0); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("a read after the end = %v", err)
	}
	// One still being written cannot be read.
	_, _, drop, err := b.newDownload("me")
	if err != nil {
		t.Fatal(err)
	}
	for id, dl := range b.downloads {
		if dl.writing {
			if _, err := b.read("me", id, 0); ops.CategoryOf(err) != ops.CategoryNotFound {
				t.Fatalf("a read of a download being written = %v", err)
			}
		}
	}
	drop()
	// A failed call drops what it wrote.
	w, _, drop, err = b.newDownload("me")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("half"))
	drop()
	// A call that wrote nothing (a repeated export the journal answered)
	// publishes nothing.
	_, publish, drop, err = b.newDownload("me")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publish(); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("an empty download = %v", err)
	}
	drop()
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("files left = %v", left)
	}
	// The writer stops at its limit instead of filling the disk.
	cw := &countingWriter{w: io.Discard, limit: 10}
	if _, err := cw.Write(make([]byte, 8)); err != nil {
		t.Fatal(err)
	}
	if _, err := cw.Write(make([]byte, 3)); ops.CategoryOf(err) != ops.CategoryPrecondition || cw.n != 8 {
		t.Fatalf("a write past the limit = %v, %d written", err, cw.n)
	}
}

// TestTheSweepAtStartRemovesOnlyItsOwnFiles: a daemon that starts removes
// the transfers a killed one left, and nothing else, in the directory it
// computed for them.
func TestTheSweepAtStartRemovesOnlyItsOwnFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")
	if err := os.MkdirAll(filepath.Join(dir, blobUploadPrefix+"a-directory"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{blobUploadPrefix + "1", blobDownloadPrefix + "2", transfers.ExportSpoolPrefix + "3", transfers.ImportSpoolPrefix + "4", "other-file"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newBlobs(dir)
	left := strings.Join(entries(t, dir), ",")
	if left != "other-file,"+blobUploadPrefix+"a-directory" {
		t.Fatalf("after the sweep = %s", left)
	}
}

// TestTheSweepDoesNotFollowALink: a transfers directory that is a link is
// not read, so nothing behind the link is removed.
func TestTheSweepDoesNotFollowALink(t *testing.T) {
	root := t.TempDir()
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, blobUploadPrefix+"keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "transfers")
	if err := os.Symlink(elsewhere, dir); err != nil {
		t.Fatal(err)
	}
	newBlobs(dir)
	if _, err := os.Stat(filepath.Join(elsewhere, blobUploadPrefix+"keep")); err != nil {
		t.Fatalf("the sweep followed the link: %v", err)
	}
}
