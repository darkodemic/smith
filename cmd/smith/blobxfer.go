package main

import (
	"context"
	"io"
	"os"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Blob transfers of the CLI (ADR-0016 F2, finding #86): an export or import
// archive travels in chunks, because one line of the control protocol holds
// at most control.MaxLineBytes. The steps are the client core's
// (internal/client/archive.go), shared with the desktop application; the
// CLI shows their progress on a task's line.

// olderDaemon is core.OlderDaemon.
func olderDaemon(err error) bool { return core.OlderDaemon(err) }

// inlineArchiveBytes is core.InlineArchiveBytes.
const inlineArchiveBytes = core.InlineArchiveBytes

// taskProgress shows the progress of an archive transfer on t's line, one
// counter per phase.
func taskProgress(t *ui.Task) core.ArchiveProgress {
	counters := map[string]*byteCounter{}
	return func(phase string, done, total int64) {
		c := counters[phase]
		if c == nil {
			c = &byteCounter{task: t, total: total}
			if phase == core.PhaseChecksum {
				c.prefix = "checksum "
			}
			counters[phase] = c
		}
		c.add(done - c.n)
	}
}

// uploadBlob checksums src, announces it and sends it to smithd in chunks,
// with the progress on t's line, and commits it. It returns the upload a
// later call names; on failure the upload is aborted.
func uploadBlob(ctx context.Context, cl *client, src *os.File, size int64, t *ui.Task) (string, error) {
	return core.UploadArchive(ctx, cl.Session, src, size, taskProgress(t))
}

// abortUpload drops an upload (core.AbortUpload).
func abortUpload(ctx context.Context, cl *client, id string) {
	core.AbortUpload(ctx, cl.Session, id)
}

// downloadBlob reads a download into w in chunks, with the progress on t's
// line (core.DownloadArchive).
func downloadBlob(ctx context.Context, cl *client, dl controlapi.BlobDownload, w io.Writer, t *ui.Task) error {
	return core.DownloadArchive(ctx, cl.Session, dl, w, taskProgress(t))
}

// saveDownload reads the archive of an export from its download into out
// (core.SaveArchive), with the CLI's words for a file that exists.
func saveDownload(ctx context.Context, cl *client, dl *controlapi.BlobDownload, out string, force bool, t *ui.Task) error {
	var s *core.Session
	if cl != nil {
		s = cl.Session
	}
	return outExists(core.SaveArchive(ctx, s, dl, out, force, taskProgress(t)))
}

// writeArchive is core.WriteArchive with the CLI's words for a file that
// exists.
func writeArchive(out string, force bool, fill func(io.Writer) error) error {
	return outExists(core.WriteArchive(out, force, fill))
}

// outExists adds the flags of the command to the refusal to replace a
// file.
func outExists(err error) error {
	if e := ops.Coerce(err); err != nil && e.Code == core.CodeArchiveExists {
		return e.WithRemediation("choose another --out FILE, or pass --force to replace it")
	}
	return err
}
