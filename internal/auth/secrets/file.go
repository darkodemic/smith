package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// File is the v1 production backend: a private 0700 directory owned by the
// daemon account, one 0600 file per reference and generation
// (`<ref>.g<generation>`), atomic write and rename, no symlink following,
// bounded size. It is access control, not encryption at rest (ADR-0011).
type File struct {
	dir string
	mu  sync.Mutex
}

// OpenFile prepares the directory (creating it 0700) and verifies ownership
// and mode; a directory owned by another account or readable by others is
// refused.
func OpenFile(dir string) (*File, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("secret store directory must be absolute")
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("secret store directory is a symbolic link")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create secret store: %w", err)
	}
	f := &File{dir: dir}
	if err := f.Health(context.Background()); err != nil {
		return nil, err
	}
	f.sweepTemporaries()
	return f, nil
}

// sweepTemporaries removes the temporary files a write that died between
// CreateTemp and the rename left behind. Each holds a credential, with the
// store's modes but under a name nothing lists or removes; the next open is
// the moment to clear them, since no write is in flight then.
func (f *File) sweepTemporaries() {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-") && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(f.dir, name))
		}
	}
}

// Kind implements Store.
func (f *File) Kind() string { return "file" }

// Dir is the store directory.
func (f *File) Dir() string { return f.dir }

// Health implements Store: directory exists, is owned by the current
// account and has no group or world bits.
func (f *File) Health(context.Context) error {
	info, err := os.Lstat(f.dir)
	if err != nil {
		return fmt.Errorf("secret store: %w", err)
	}
	if !info.IsDir() {
		return errors.New("secret store path is not a directory")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("secret store directory %s has mode %04o; it must be 0700", f.dir, perm)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("secret store directory %s is owned by uid %d, not by the daemon account", f.dir, st.Uid)
	}
	return nil
}

func (f *File) path(ref string, gen int) string {
	return filepath.Join(f.dir, ref+".g"+strconv.Itoa(gen))
}

// generations lists the stored generations of a reference, ascending.
func (f *File) generations(ref string) ([]int, error) {
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return nil, fmt.Errorf("secret store: %w", err)
	}
	var gens []int
	prefix := ref + ".g"
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		// Anything under a reference's name that is not a regular file is
		// tampering; fail closed for that reference.
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("secret store: %s is not a regular file", name)
		}
		n, err := strconv.Atoi(strings.TrimPrefix(name, prefix))
		if err != nil || n < 1 {
			return nil, fmt.Errorf("secret store: unexpected entry %s", name)
		}
		gens = append(gens, n)
	}
	sort.Ints(gens)
	return gens, nil
}

func (f *File) write(ref string, gen int, value []byte) error {
	tmp, err := os.CreateTemp(f.dir, "."+ref+".tmp-*")
	if err != nil {
		return fmt.Errorf("secret store: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("secret store: %w", err)
	}
	if _, err := tmp.Write(value); err != nil {
		cleanup()
		return fmt.Errorf("secret store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("secret store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("secret store: %w", err)
	}
	target := f.path(ref, gen)
	if err := refuseSymlink(target); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("secret store: %w", err)
	}
	return nil
}

// Import implements Store.
func (f *File) Import(_ context.Context, ref string, value []byte) (int, error) {
	if err := validate(ref, value); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gens, err := f.generations(ref)
	if err != nil {
		return 0, err
	}
	if len(gens) > 0 {
		return 0, errors.New("secret reference already exists")
	}
	if err := f.write(ref, 1, value); err != nil {
		return 0, err
	}
	return 1, nil
}

// Replace implements Store: the new generation is written and renamed into
// place before the previous ones are removed.
func (f *File) Replace(_ context.Context, ref string, value []byte) (int, error) {
	if err := validate(ref, value); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gens, err := f.generations(ref)
	if err != nil {
		return 0, err
	}
	if len(gens) == 0 {
		return 0, ErrNotFound
	}
	next := gens[len(gens)-1] + 1
	if err := f.write(ref, next, value); err != nil {
		return 0, err
	}
	for _, g := range gens {
		_ = os.Remove(f.path(ref, g))
	}
	return next, nil
}

// Resolve implements Store.
func (f *File) Resolve(_ context.Context, ref string, generation int) (Secret, error) {
	if !ValidRef(ref) {
		return Secret{}, ErrInvalidRef
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gens, err := f.generations(ref)
	if err != nil {
		return Secret{}, err
	}
	if len(gens) == 0 {
		return Secret{}, ErrNotFound
	}
	if gens[len(gens)-1] != generation {
		return Secret{}, ErrGenerationGone
	}
	p := f.path(ref, generation)
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return Secret{}, fmt.Errorf("secret store: %w", err)
	}
	file := os.NewFile(uintptr(fd), p)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return Secret{}, fmt.Errorf("secret store: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > MaxSecretBytes || info.Mode().Perm()&0o077 != 0 {
		return Secret{}, errors.New("secret store: secret file is not a private regular file")
	}
	buf := make([]byte, info.Size())
	n, err := file.Read(buf)
	if err != nil && n == 0 {
		return Secret{}, fmt.Errorf("secret store: %w", err)
	}
	return New(buf[:n]), nil
}

// Current implements Store.
func (f *File) Current(_ context.Context, ref string) (int, error) {
	if !ValidRef(ref) {
		return 0, ErrInvalidRef
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gens, err := f.generations(ref)
	if err != nil {
		return 0, err
	}
	if len(gens) == 0 {
		return 0, ErrNotFound
	}
	return gens[len(gens)-1], nil
}

// Remove implements Store.
func (f *File) Remove(_ context.Context, ref string) error {
	if !ValidRef(ref) {
		return ErrInvalidRef
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	gens, err := f.generations(ref)
	if err != nil {
		return err
	}
	for _, g := range gens {
		if err := os.Remove(f.path(ref, g)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("secret store: %w", err)
		}
	}
	return nil
}

func refuseSymlink(p string) error {
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("secret store: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("secret store: %s is a symbolic link; refusing", p)
	}
	return nil
}

var _ Store = (*File)(nil)
