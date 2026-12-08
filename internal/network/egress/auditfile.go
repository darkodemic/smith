package egress

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// RotatingFile is an append-only log file that rotates by size: when a write
// would take the file past MaxBytes, the file becomes <path>.1, earlier
// rotations move up, the oldest beyond Keep is removed, and a new file is
// opened. One JSON line per request and per close otherwise grows the audit
// log without bound on the root file system (review finding A-I6). Writes
// are serialized; a rotation that fails keeps writing to the current file
// and reports the failure through the returned error of that write.
type RotatingFile struct {
	Path     string
	MaxBytes int64
	Keep     int

	mu   sync.Mutex
	f    *os.File
	size int64
}

// auditFileMode is the mode of a log file: the group may read it. In the
// installed layout the directory carries the control group with the setgid
// bit, so the group is smithd's and `smith egress log` can read the file;
// the unit's UMask keeps everyone else out.
const auditFileMode = 0o640

// OpenRotatingFile opens (or creates, mode 0640) the log at path. A file
// left by a build that wrote it for the owner alone is moved aside first,
// see moveStaleAside.
func OpenRotatingFile(path string, maxBytes int64, keep int) (*RotatingFile, error) {
	r := &RotatingFile{Path: path, MaxBytes: maxBytes, Keep: keep}
	r.moveStaleAside()
	if err := r.open(); err != nil {
		return nil, err
	}
	return r, nil
}

// moveStaleAside rotates an existing log that the directory's group cannot
// read, so that the file written from now on can be. Before
// `smith egress log` the proxy wrote 0600 files in a directory of its own
// group; the owner can widen the mode but cannot hand a file to a group it
// is not a member of, while a new file in a setgid directory gets the
// directory's group by itself. It does nothing outside a setgid directory,
// where the group of a file says nothing about who should read it.
func (r *RotatingFile) moveStaleAside() {
	path := filepath.Clean(r.Path)
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return
	}
	file, err := os.Lstat(path)
	if err != nil || !file.Mode().IsRegular() {
		return
	}
	dirStat, ok1 := dir.Sys().(*syscall.Stat_t)
	fileStat, ok2 := file.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return
	}
	if !staleForGroup(dir.Mode(), dirStat.Gid, file.Mode(), fileStat.Gid) {
		return
	}
	if fileStat.Gid == dirStat.Gid {
		// Only the mode is in the way, and the owner may change that.
		_ = os.Chmod(path, auditFileMode)
		return
	}
	_ = r.shift()
}

// staleForGroup reports whether a log file in a setgid directory is out of
// reach of the directory's group: it belongs to another group or the group
// may not read it.
func staleForGroup(dirMode os.FileMode, dirGID uint32, fileMode os.FileMode, fileGID uint32) bool {
	if dirMode&os.ModeSetgid == 0 {
		return false
	}
	return fileGID != dirGID || fileMode.Perm()&0o040 == 0
}

func (r *RotatingFile) open() error {
	f, err := os.OpenFile(filepath.Clean(r.Path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, auditFileMode)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r.f, r.size = f, info.Size()
	return nil
}

// Write implements io.Writer. A record is never split across two files.
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.MaxBytes > 0 && r.size > 0 && r.size+int64(len(p)) > r.MaxBytes {
		if err := r.rotateLocked(); err != nil {
			return 0, fmt.Errorf("audit log rotation: %w", err)
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// rotateLocked closes the current file, shifts the kept rotations by one
// and opens a fresh file under Path.
func (r *RotatingFile) rotateLocked() error {
	if err := r.f.Close(); err != nil {
		return err
	}
	if err := r.shift(); err != nil {
		// The current file could not move aside: keep appending to it
		// rather than losing records.
		_ = r.open()
		return err
	}
	return r.open()
}

// shift moves the current file to <path>.1 and the kept rotations up by
// one, dropping the oldest beyond Keep. A missing current file is fine.
func (r *RotatingFile) shift() error {
	keep := r.Keep
	if keep < 1 {
		keep = 1
	}
	_ = os.Remove(fmt.Sprintf("%s.%d", r.Path, keep))
	for i := keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", r.Path, i), fmt.Sprintf("%s.%d", r.Path, i+1))
	}
	if err := os.Rename(r.Path, r.Path+".1"); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Close closes the current file.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}
