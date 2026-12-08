// Package transfers owns the daemon's transfers directory: the blob
// uploads and downloads of the control channel (ADR-0016 F2) and the spool
// files an export or import writes while it runs. Large archives never sit
// in memory or in the system's temporary directory, which may be a tmpfs;
// they sit here, on the disk of the state directory, in a directory nobody
// but the runtime account may enter.
package transfers

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/securedir"
)

// DirName is the transfers directory below the state directory.
const DirName = "transfers"

// The prefixes name the files of each user of the directory. The sweep at
// daemon start removes regular files with these prefixes and nothing else.
const (
	UploadPrefix      = "upload-"
	DownloadPrefix    = "download-"
	ExportSpoolPrefix = "export-"
	ImportSpoolPrefix = "import-"
)

// Reserve is the free space a transfer leaves on the filesystem of the
// state directory: the registry and the journal live there and must still
// be written when an archive fills the rest.
const Reserve = 1 << 30

// Dir returns the transfers directory of a state directory.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, DirName)
}

// Ensure makes dir exist as a real directory of the running account with
// mode 0700, without following a symbolic link at any component, and
// tightens the mode of one that already exists.
func Ensure(dir string) error {
	if _, err := securedir.EnsureDir(dir, 0o700, os.Getuid(), os.Getgid()); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "transfer directory "+dir+" cannot be prepared")
	}
	return nil
}

// Free returns the bytes available to the running account on the
// filesystem holding dir.
func Free(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, ops.Wrap(ops.CategoryInternal, err, "free space of "+dir+" cannot be read")
	}
	free := st.Bavail * blockSize(&st)
	if free > 1<<62 {
		free = 1 << 62
	}
	return int64(free), nil
}

// FreeOf is Free; a test replaces it to play a full disk.
var FreeOf = Free

// Room refuses when writing need more bytes to dir would leave less than
// Reserve free.
func Room(dir string, need int64) error {
	free, err := FreeOf(dir)
	if err != nil {
		return err
	}
	if free-need < Reserve {
		return ops.Newf(ops.CategoryPrecondition, "%d bytes are free next to the state directory; the transfer needs %d and leaves %d free for the registry", free, need, int64(Reserve)).
			WithCode("TRANSFER_NO_SPACE").
			WithRemediation("free disk space on the filesystem of the state directory, then retry")
	}
	return nil
}

// Sweep removes the regular files a killed daemon left in dir, by the
// prefixes above, and nothing else.
func Sweep(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		for _, p := range []string{UploadPrefix, DownloadPrefix, ExportSpoolPrefix, ImportSpoolPrefix} {
			if strings.HasPrefix(name, p) {
				_ = os.Remove(filepath.Join(dir, name))
				break
			}
		}
	}
}

// RoomWriter writes to W and checks Room every Every bytes, so a file
// whose final size nobody knows in advance (an export) stops before it
// fills the filesystem of the state directory instead of after.
type RoomWriter struct {
	W       io.Writer
	Dir     string
	Every   int64
	since   int64
	started bool
}

// CheckEvery is how often a RoomWriter of the daemon looks at the free
// space.
const CheckEvery = 64 << 20

func (w *RoomWriter) Write(p []byte) (int, error) {
	if !w.started || w.since >= w.Every {
		if err := Room(w.Dir, w.Every); err != nil {
			return 0, err
		}
		w.started, w.since = true, 0
	}
	n, err := w.W.Write(p)
	w.since += int64(n)
	return n, err
}
