// Package securedir creates directories and files below a directory that a
// less trusted account owns, without ever letting a symbolic link that
// account could plant redirect root's work. Every step works on file
// descriptors: directories are opened component by component with
// O_NOFOLLOW, ownership and modes are set through fchown and fchmod on the
// open descriptor, and files are written to a temporary entry in the open
// directory and renamed into place. A link is followed only where nobody
// but root could have placed it: inside a directory owned by root that
// neither group nor others may write to.
//
// The setup applier uses this for everything it writes as root under
// /var/lib (the runtime account's home and the state directory), and smithd
// for the token directory it prepares as root under /run/smith at
// every start.
package securedir

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// maxReadBytes bounds ReadFile: the files setup compares are configuration
// and unit files, never large.
const maxReadBytes = 64 << 20

// NoChange leaves the owner or group as it is when passed to EnsureDir or
// WriteFile.
const NoChange = -1

// ErrSymlink is returned when a path component is a symbolic link in a
// place where one must not be followed.
var ErrSymlink = errors.New("symbolic link refused")

// EnsureDir makes path exist as a real directory with the given mode (the
// permission bits and the setuid, setgid and sticky bits, as in chmod) and
// owner, like `install -d -m MODE -o OWNER -g GROUP` but without following
// a link at any component. Missing parents are created with mode 0755 and,
// inside a directory the owner account already owns, given to that account.
// It returns whether the final directory was created by this call.
func EnsureDir(path string, mode uint32, uid, gid int) (created bool, err error) {
	parent, base, err := split(path)
	if err != nil {
		return false, err
	}
	dirfd, err := openDir(parent, true, uid, gid)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	fd, created, err := openChildDir(dirfd, base, true, mode&0o7777)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Fchmod(fd, mode&0o7777); err != nil {
		return created, fmt.Errorf("chmod %s: %w", path, err)
	}
	if err := unix.Fchown(fd, uid, gid); err != nil {
		return created, fmt.Errorf("chown %s: %w", path, err)
	}
	return created, nil
}

// WriteFile writes content to path atomically with the given mode and
// owner: the content goes to a temporary entry in the (link-checked) parent
// directory, is synced, and replaces path by rename. A link at path is
// replaced by the file, never written through. Missing parents are created
// as EnsureDir does.
func WriteFile(path string, content []byte, mode uint32, uid, gid int) error {
	parent, base, err := split(path)
	if err != nil {
		return err
	}
	dirfd, err := openDir(parent, true, uid, gid)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dirfd) }()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmp := ".smith-setup-" + hex.EncodeToString(suffix[:])
	fd, err := unix.Openat(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return fmt.Errorf("create %s in %s: %w", tmp, parent, err)
	}
	cleanup := func() { _ = unix.Unlinkat(dirfd, tmp, 0) }
	f := os.NewFile(uintptr(fd), filepath.Join(parent, tmp))
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Chmod(os.FileMode(mode & 0o777)); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Chown(uid, gid); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := unix.Renameat(dirfd, tmp, dirfd, base); err != nil {
		cleanup()
		return fmt.Errorf("rename %s into place: %w", path, err)
	}
	_ = unix.Fsync(dirfd)
	return nil
}

// ReadFile reads path without following a link at any component that a
// non-root account could have planted.
func ReadFile(path string) ([]byte, error) {
	f, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReadBytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxReadBytes)
	}
	return data, nil
}

// Open opens path for reading the same way ReadFile does. The caller closes
// the file; Stat on it reports the real file, never a link.
func Open(path string) (*os.File, error) {
	parent, base, err := split(path)
	if err != nil {
		return nil, err
	}
	dirfd, err := openDir(parent, false, NoChange, NoChange)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	fd, err := unix.Openat(dirfd, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%s: %w", path, ErrSymlink)
		}
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

func split(path string) (parent, base string, err error) {
	if !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("refusing relative path %q", path)
	}
	clean := filepath.Clean(path)
	if clean == "/" {
		return "", "", errors.New("refusing to operate on /")
	}
	return filepath.Dir(clean), filepath.Base(clean), nil
}

// openDir walks dir from / and returns an open descriptor of it. Each
// component is opened with O_NOFOLLOW; a link is followed only inside a
// root-owned directory that nobody else may write to. With create, a
// missing component is made (0755) and, when its parent belongs to the
// account uid, handed to uid and gid; an existing root-owned directory in
// that account's space is handed over too, so that a user manager can read
// what root put there. uid NoChange disables both.
func openDir(dir string, create bool, uid, gid int) (int, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	cur := "/"
	for _, comp := range strings.Split(strings.Trim(dir, "/"), "/") {
		if comp == "" {
			continue
		}
		next, _, err := openChildDir(fd, comp, create, 0o755)
		if err != nil {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("%s: %w", filepath.Join(cur, comp), err)
		}
		if uid != NoChange {
			if err := handOver(fd, next, uid, gid); err != nil {
				_ = unix.Close(fd)
				_ = unix.Close(next)
				return -1, fmt.Errorf("%s: %w", filepath.Join(cur, comp), err)
			}
		}
		_ = unix.Close(fd)
		fd = next
		cur = filepath.Join(cur, comp)
	}
	return fd, nil
}

// openChildDir opens name under dirfd as a directory without following a
// link, creating it when create is set and it is missing.
func openChildDir(dirfd int, name string, create bool, mode uint32) (fd int, created bool, err error) {
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err = unix.Openat(dirfd, name, flags, 0)
	switch {
	case err == nil:
		return fd, false, nil
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR) && isSymlinkAt(dirfd, name):
		// Linux answers ENOTDIR rather than ELOOP when O_DIRECTORY and
		// O_NOFOLLOW meet a link, so both spellings land here.
		if !rootOnlyWritable(dirfd) {
			return -1, false, ErrSymlink
		}
		// Only root writes here, so the link is root's own (for example a
		// distribution that links one system directory to another).
		fd, err = unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return -1, false, err
		}
		return fd, false, nil
	case errors.Is(err, unix.ENOENT) && create:
		if err := unix.Mkdirat(dirfd, name, mode); err != nil && !errors.Is(err, unix.EEXIST) {
			return -1, false, err
		}
		fd, err = unix.Openat(dirfd, name, flags, 0)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || (errors.Is(err, unix.ENOTDIR) && isSymlinkAt(dirfd, name)) {
				return -1, false, ErrSymlink
			}
			return -1, false, err
		}
		return fd, true, nil
	case errors.Is(err, unix.ENOTDIR):
		return -1, false, errors.New("exists and is not a directory")
	default:
		return -1, false, err
	}
}

// isSymlinkAt reports whether name under dirfd is a symbolic link.
func isSymlinkAt(dirfd int, name string) bool {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false
	}
	return st.Mode&unix.S_IFMT == unix.S_IFLNK
}

// rootOnlyWritable reports whether the directory behind fd is owned by root
// and writable by nobody else.
func rootOnlyWritable(fd int) bool {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false
	}
	return st.Uid == 0 && st.Mode&0o022 == 0
}

// handOver gives a directory inside an account's space to that account: a
// child of a directory the account owns is chowned when it is still root's.
func handOver(parentfd, fd, uid, gid int) error {
	var parent, child unix.Stat_t
	if err := unix.Fstat(parentfd, &parent); err != nil {
		return err
	}
	if err := unix.Fstat(fd, &child); err != nil {
		return err
	}
	if uid <= 0 || int(parent.Uid) != uid || child.Uid != 0 {
		return nil
	}
	return unix.Fchown(fd, uid, gid)
}
