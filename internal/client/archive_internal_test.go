package client

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

// TestAnExportToAFilesystemWithoutHardLinks: where link(2) is refused (a
// vfat or exFAT stick), the archive still gets its name, and an existing
// file is still not replaced without force.
func TestAnExportToAFilesystemWithoutHardLinks(t *testing.T) {
	saved := linkFile
	linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	t.Cleanup(func() { linkFile = saved })
	out := filepath.Join(t.TempDir(), "a.tar")
	fill := func(w io.Writer) error { _, err := w.Write([]byte("archive")); return err }
	if err := WriteArchive(out, false, fill); err != nil {
		t.Fatalf("an export without hard links = %v", err)
	}
	if data, err := os.ReadFile(out); err != nil || string(data) != "archive" {
		t.Fatalf("the archive = %q, %v", data, err)
	}
	if err := WriteArchive(out, false, fill); ops.CategoryOf(err) != ops.CategoryPrecondition || ops.Coerce(err).Code != CodeArchiveExists {
		t.Fatalf("an export over an existing file without hard links = %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(out)); len(entries) != 1 {
		t.Fatalf("the directory holds %v", entries)
	}
}
