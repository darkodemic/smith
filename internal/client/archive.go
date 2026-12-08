package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Export and import archives travel between a front end and smithd in
// chunks (ADR-0016 F2, finding #86), because one line of the control
// protocol holds at most control.MaxLineBytes. The CLI and the desktop
// application share these steps; each says the progress in its own way.

// ArchiveChunkTimeout bounds one chunk call.
const ArchiveChunkTimeout = 2 * time.Minute

// InlineArchiveBytes bounds an archive sent in one call to a daemon from
// before the blob transfers: the call travels in one line of
// control.MaxLineBytes, as base64, with the other parameters.
const InlineArchiveBytes = control.MaxLineBytes/4*3 - 4096

// CodeArchiveExists marks the refusal of WriteArchive to replace a file.
const CodeArchiveExists = "ARCHIVE_EXISTS"

// Phases of an archive transfer, for ArchiveProgress.
const (
	PhaseChecksum = "checksum"
	PhaseUpload   = "upload"
	PhaseDownload = "download"
)

// ArchiveProgress is told how far a phase of a transfer is: done of total
// bytes. It is called often; a caller that shows it thins it out itself.
type ArchiveProgress func(phase string, done, total int64)

func (p ArchiveProgress) tell(phase string, done, total int64) {
	if p != nil {
		p(phase, done, total)
	}
}

// OlderDaemon reports whether err is how a daemon from before the blob
// transfers refuses them, as Session.Call reports it (SkewError): it does
// not know a blob method, or the download or upload_id parameter of an
// export or import. The caller can then move the archive in one call, as
// before, which fits only a nearly empty sandbox.
func OlderDaemon(err error) bool {
	if err == nil {
		return false
	}
	e := ops.Coerce(err)
	if e.Code != CodeDaemonOlder {
		return false
	}
	return strings.HasSuffix(e.Message, " does not know "+controlapi.MethodBlobUploadBegin) ||
		strings.HasSuffix(e.Message, " does not know the parameter download of "+controlapi.MethodSandboxExport) ||
		strings.HasSuffix(e.Message, " does not know the parameter upload_id of "+controlapi.MethodSandboxImport)
}

// UploadArchive checksums the size bytes of src, announces them and sends
// them to smithd in chunks, and commits the upload. It returns the upload
// a later call names; on failure the upload is aborted.
func UploadArchive(ctx context.Context, s *Session, src io.ReaderAt, size int64, progress ArchiveProgress) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.TeeReader(io.NewSectionReader(src, 0, size), &phaseCounter{phase: PhaseChecksum, total: size, tell: progress})); err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the archive")
	}
	var begin controlapi.BlobUploadBeginResult
	if err := s.Call(ctx, controlapi.MethodBlobUploadBegin, controlapi.BlobUploadBeginParams{Size: size, SHA256: hex.EncodeToString(h.Sum(nil))}, &begin, nil, time.Minute); err != nil {
		return "", err
	}
	chunk := begin.ChunkBytes
	if chunk <= 0 || chunk > controlapi.BlobChunkBytes {
		chunk = controlapi.BlobChunkBytes
	}
	fail := func(err error) (string, error) {
		AbortUpload(ctx, s, begin.UploadID)
		return "", err
	}
	buf := make([]byte, chunk)
	var sent int64
	for sent < size {
		n, err := src.ReadAt(buf, sent)
		if n == 0 {
			if err == nil {
				err = io.ErrUnexpectedEOF
			}
			return fail(ops.Wrap(ops.CategoryInvalidInput, err, "reading the archive failed"))
		}
		var res controlapi.BlobUploadChunkResult
		if err := s.Call(ctx, controlapi.MethodBlobUploadChunk, controlapi.BlobUploadChunkParams{UploadID: begin.UploadID, Offset: sent, Data: buf[:n]}, &res, nil, ArchiveChunkTimeout); err != nil {
			return fail(err)
		}
		sent = res.Received
		progress.tell(PhaseUpload, sent, size)
	}
	if err := s.Call(ctx, controlapi.MethodBlobUploadCommit, controlapi.BlobUploadParams{UploadID: begin.UploadID}, nil, nil, time.Minute); err != nil {
		return fail(err)
	}
	return begin.UploadID, nil
}

// AbortUpload drops an upload. It reaches the daemon even when ctx was
// cancelled; otherwise the spool stays until it expires.
func AbortUpload(ctx context.Context, s *Session, id string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = s.Call(actx, controlapi.MethodBlobUploadAbort, controlapi.BlobUploadParams{UploadID: id}, nil, nil, 30*time.Second)
}

// DownloadArchive reads a download into w in chunks, checks its size and
// SHA-256, and ends it on the daemon whatever happened.
func DownloadArchive(ctx context.Context, s *Session, dl controlapi.BlobDownload, w io.Writer, progress ArchiveProgress) error {
	defer endDownload(ctx, s, dl.DownloadID)
	h := sha256.New()
	out := io.MultiWriter(w, h)
	var got int64
	for got < dl.Size {
		var res controlapi.BlobDownloadChunkResult
		if err := s.Call(ctx, controlapi.MethodBlobDownloadChunk, controlapi.BlobDownloadChunkParams{DownloadID: dl.DownloadID, Offset: got}, &res, nil, ArchiveChunkTimeout); err != nil {
			return err
		}
		if len(res.Data) == 0 || got+int64(len(res.Data)) > dl.Size {
			return ops.Newf(ops.CategoryBackend, "the daemon sent %d bytes at offset %d of a %d byte archive", len(res.Data), got, dl.Size)
		}
		if _, err := out.Write(res.Data); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot write the archive")
		}
		got += int64(len(res.Data))
		progress.tell(PhaseDownload, got, dl.Size)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); sum != strings.ToLower(dl.SHA256) {
		return ops.New(ops.CategoryBackend, "the archive's sha256 does not match what the daemon announced; the transfer is corrupt").
			WithRemediation("run the export again")
	}
	return nil
}

// endDownload ends a download on the daemon, also when ctx was cancelled.
func endDownload(ctx context.Context, s *Session, id string) {
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	_ = s.Call(ectx, controlapi.MethodBlobDownloadEnd, controlapi.BlobDownloadParams{DownloadID: id}, nil, nil, 30*time.Second)
}

// SaveArchive reads the archive of an export from its download into out,
// as WriteArchive writes. A download of no bytes is no archive: the
// daemon of this build never publishes one, and an empty file must not
// pass for an export.
func SaveArchive(ctx context.Context, s *Session, dl *controlapi.BlobDownload, out string, force bool, progress ArchiveProgress) error {
	if dl == nil || dl.Size <= 0 {
		return ops.New(ops.CategoryBackend, "the daemon answered the export without the archive")
	}
	read := false
	err := WriteArchive(out, force, func(w io.Writer) error {
		read = true
		return DownloadArchive(ctx, s, *dl, w, progress)
	})
	if !read {
		// No file to write into: the download is ended here, or it would
		// hold a transfer of the daemon until it expires.
		endDownload(ctx, s, dl.DownloadID)
	}
	return err
}

// linkFile is os.Link; a test replaces it to play a filesystem without
// hard links.
var linkFile = os.Link

// WriteArchive writes an archive with fill into a new file beside out and
// moves it to out once it is whole (for a download: once its checksum
// holds). Without force it never replaces a file: the name is taken with
// a hard link, which fails when something took it meanwhile, and the
// refusal carries CodeArchiveExists. A failed transfer leaves out as it
// was and removes the partial file.
func WriteArchive(out string, force bool, fill func(io.Writer) error) error {
	f, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".part-*")
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write beside "+out)
	}
	partial := f.Name()
	defer func() { _ = os.Remove(partial) }()
	err = fill(f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return ops.Coerce(err)
	}
	exists := ops.New(ops.CategoryPrecondition, out+" exists").WithCode(CodeArchiveExists)
	switch {
	case force:
		err = os.Rename(partial, out)
	default:
		err = linkFile(partial, out)
		if errors.Is(err, fs.ErrExist) {
			return exists
		}
		if err != nil {
			// A filesystem without hard links (vfat, exFAT, many FUSE
			// mounts): the name is checked once more and taken by a
			// rename, which is what such a filesystem offers.
			if _, lerr := os.Lstat(out); lerr == nil {
				return exists
			}
			err = os.Rename(partial, out)
		}
	}
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+out)
	}
	return nil
}

// phaseCounter tells progress how many bytes passed through it.
type phaseCounter struct {
	phase string
	total int64
	n     int64
	tell  ArchiveProgress
}

func (c *phaseCounter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	c.tell.tell(c.phase, c.n, c.total)
	return len(p), nil
}

// ImportPlan is what an import of an archive made, or for a dry run would
// make (sandbox.ImportPlan).
type ImportPlan struct {
	Manifest  ExportManifest `json:"manifest"`
	Name      string         `json:"name"`
	SandboxID string         `json:"sandbox_id,omitempty"`
	Created   bool           `json:"created"`
	Warnings  []string       `json:"warnings,omitempty"`
	// Profile, Image, Terminal and Network are what the sandbox is created
	// with; Image is empty for HostImage, the host's default. A daemon
	// before 1 December 2026 sends none of them.
	Profile   string `json:"profile"`
	Image     string `json:"image,omitempty"`
	HostImage string `json:"host_image,omitempty"`
	Terminal  string `json:"terminal,omitempty"`
	Network   string `json:"network"`
}

// ExportManifest is the description an archive carries of the sandbox it
// was made from (sandbox.ExportManifest). It is the archive's word, not
// the daemon's: it may say anything.
type ExportManifest struct {
	ExportedAt time.Time        `json:"exported_at"`
	Sandbox    ExportedSandbox  `json:"sandbox"`
	Volumes    []ExportedVolume `json:"volumes"`
}

// ExportedSandbox is the sandbox an archive was made from
// (sandbox.ExportedSandbox).
type ExportedSandbox struct {
	Name            string `json:"name"`
	Project         string `json:"project,omitempty"`
	Profile         string `json:"profile"`
	Adapter         string `json:"adapter"`
	NativeSessionID string `json:"native_session_id,omitempty"`
}

// ExportedVolume is one volume of an archive (sandbox.ExportedVolume).
type ExportedVolume struct {
	Role  string `json:"role"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// ExportTo writes an archive of the stopped sandbox name into the new file
// out, which it never replaces (WriteArchive). It returns the archive's
// size. Against a daemon from before the blob transfers the archive comes
// in the result of one call, which holds only a nearly empty sandbox.
func ExportTo(ctx context.Context, s *Session, name string, includeCache bool, out string, progress ArchiveProgress, daemon func(control.Progress)) (int64, error) {
	var res controlapi.ExportResult
	err := s.Call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: name, IncludeCache: includeCache, Download: true}, &res, daemon, LifecycleTimeout)
	if err != nil && OlderDaemon(err) {
		res = controlapi.ExportResult{}
		if err := s.Scoped("inline").Call(ctx, controlapi.MethodSandboxExport, controlapi.ExportParams{Name: name, IncludeCache: includeCache}, &res, daemon, LifecycleTimeout); err != nil {
			return 0, err
		}
		if len(res.Archive) == 0 {
			return 0, ops.New(ops.CategoryBackend, "the daemon answered the export without the archive")
		}
		return int64(len(res.Archive)), WriteArchive(out, false, func(w io.Writer) error {
			_, err := w.Write(res.Archive)
			return err
		})
	}
	if err != nil {
		return 0, err
	}
	if err := SaveArchive(ctx, s, res.Download, out, false, progress); err != nil {
		return 0, err
	}
	return res.Download.Size, nil
}

// Upload is an archive handed to smithd for an import: either an upload
// it holds, or, for a daemon from before the blob transfers, the bytes
// that go in the call.
type Upload struct {
	ID     string
	inline []byte
}

// UploadForImport hands the size bytes of src to smithd. Against a daemon
// from before the blob transfers an archive of at most
// InlineArchiveBytes is read to go in the call instead; a larger one is
// refused with that daemon's error.
func UploadForImport(ctx context.Context, s *Session, src io.ReaderAt, size int64, progress ArchiveProgress) (Upload, error) {
	id, err := UploadArchive(ctx, s, src, size, progress)
	if err == nil {
		return Upload{ID: id}, nil
	}
	if !OlderDaemon(err) || size > InlineArchiveBytes {
		return Upload{}, err
	}
	data, rerr := io.ReadAll(io.NewSectionReader(src, 0, size))
	if rerr != nil {
		return Upload{}, ops.Wrap(ops.CategoryInvalidInput, rerr, "cannot read the archive")
	}
	return Upload{inline: data}, nil
}

// Drop ends an upload on the daemon; an import that used it up made it
// gone already.
func (u Upload) Drop(ctx context.Context, s *Session) {
	if u.ID != "" {
		AbortUpload(ctx, s, u.ID)
	}
}

// Import imports the archive of u with params, of which the archive
// fields are filled here. A dry run leaves the upload for the import that
// follows; the two take sessions of their own scope, since one session
// replays the outcome of a repeated call.
func Import(ctx context.Context, s *Session, u Upload, params controlapi.ImportParams, daemon func(control.Progress)) (*ImportPlan, error) {
	params.UploadID, params.Archive = u.ID, u.inline
	scope := "import"
	if params.DryRun {
		scope = "import-check"
	}
	var out ImportPlan
	if err := s.Scoped(scope).Call(ctx, controlapi.MethodSandboxImport, params, &out, daemon, LifecycleTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
