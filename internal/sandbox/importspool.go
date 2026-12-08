package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfers"
)

// An import reads the archive once, from the stream it is given, into spool
// files of the transfers directory, and validates and restores the volumes
// from those files. Nothing of the archive is held in memory beyond a
// copy buffer and the manifest: an archive of many gigabytes must not cost
// the daemon its size in RAM (finding C9 of the code review of October
// 2026, and finding #86).
const (
	// maxManifestBytes bounds the manifest, which carries the policy of
	// the sandbox and a few lists; the import returns it in its result,
	// which travels in one line of the control protocol.
	maxManifestBytes = 256 << 10
	// maxExportEntries bounds the entries of an archive: an export writes
	// two or three volumes and the manifest.
	maxExportEntries = 16
)

// spoolDir returns the directory an export or import spools to: the
// daemon's transfers directory, on the disk of the state directory.
func (s *Service) spoolDir() (string, error) {
	if s.cfg == nil || s.cfg.Runtime.StateDir == "" {
		return "", ops.New(ops.CategoryPrecondition, "no state directory is configured for the spool of an export or import")
	}
	dir := transfers.Dir(s.cfg.Runtime.StateDir)
	if err := transfers.Ensure(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// spooledExport is an export archive split into its manifest and one spool
// file per entry.
type spooledExport struct {
	manifest *ExportManifest
	entries  map[string]*os.File
	// bytes is what the entries hold together.
	bytes int64
}

// spoolCheckEvery is how often the spool of an import looks at the free
// space of the transfers directory.
const spoolCheckEvery = 64 << 20

// sourceReader reads the archive, stops when the call is cancelled, and
// remembers its own error, so a failure of the source is told apart from
// one of the spool.
type sourceReader struct {
	ctx context.Context
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return 0, err
	}
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// spoolWriter remembers an error of the spool, so it is told apart from
// one of the archive (a truncated archive is the operator's input, a full
// disk the daemon's).
type spoolWriter struct {
	w   io.Writer
	err error
}

func (s *spoolWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

// sparse reports whether an entry is a sparse file. The archive reader
// expands one into its logical size, which may be any number of zeros for
// a few bytes of archive; an export never writes one, so an archive that
// holds one is refused rather than allowed to fill the disk.
func sparse(hdr *tar.Header) bool {
	if hdr.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// remove closes and removes the spool files, by the names this import
// created.
func (a *spooledExport) remove() {
	for name, f := range a.entries {
		_ = f.Close()
		_ = os.Remove(f.Name())
		delete(a.entries, name)
	}
}

// spoolExport reads the outer archive from r: the manifest into memory,
// bounded, and every other entry into its own spool file in dir. The
// manifest comes last in an export, so the entries are kept until it says
// which of them are volumes. The spool keeps the reserve of the transfers
// directory, and a cancelled call stops it.
func spoolExport(ctx context.Context, r io.Reader, dir string) (*spooledExport, error) {
	out := &spooledExport{entries: map[string]*os.File{}}
	fail := func(err error) (*spooledExport, error) {
		out.remove()
		return nil, err
	}
	src := &sourceReader{ctx: ctx, r: r}
	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(ops.Wrap(ops.CategoryInvalidInput, err, "the export archive does not parse"))
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if strings.Contains(hdr.Name, "..") || strings.HasPrefix(hdr.Name, "/") {
			return fail(ops.Newf(ops.CategoryInvalidInput, "the export archive holds an unsafe entry name %q", hdr.Name))
		}
		if sparse(hdr) {
			return fail(ops.Newf(ops.CategoryInvalidInput, "the export archive holds a sparse entry %q, which an export never writes", hdr.Name))
		}
		if hdr.Name == ManifestName {
			if out.manifest != nil {
				return fail(ops.New(ops.CategoryInvalidInput, "the export archive holds two manifests"))
			}
			m, err := decodeManifest(tr)
			if err != nil {
				return fail(err)
			}
			out.manifest = m
			continue
		}
		if _, dup := out.entries[hdr.Name]; dup {
			return fail(ops.Newf(ops.CategoryInvalidInput, "the export archive holds %s twice", hdr.Name))
		}
		if len(out.entries) >= maxExportEntries {
			return fail(ops.Newf(ops.CategoryInvalidInput, "the export archive holds more than %d entries", maxExportEntries))
		}
		f, err := os.CreateTemp(dir, transfers.ImportSpoolPrefix+"*")
		if err != nil {
			return fail(ops.Wrap(ops.CategoryInternal, err, "the import spool file cannot be created"))
		}
		out.entries[hdr.Name] = f
		out.bytes += hdr.Size
		w := &spoolWriter{w: &transfers.RoomWriter{W: f, Dir: dir, Every: spoolCheckEvery}}
		if _, err := io.Copy(w, tr); err != nil { //nolint:gosec // G110: no entry is sparse, so the entries hold at most the bytes of the archive
			if w.err != nil {
				return fail(wrapWrite(ops.CategoryInternal, err, "the import spool file cannot be written"))
			}
			if src.err != nil && errors.Is(err, src.err) && !errors.Is(err, io.ErrUnexpectedEOF) {
				return fail(err)
			}
			return fail(ops.Wrap(ops.CategoryInvalidInput, err, "reading "+hdr.Name))
		}
	}
	m := out.manifest
	switch {
	case m == nil:
		return fail(ops.New(ops.CategoryInvalidInput, "the archive has no "+ManifestName+"; it is not a Smith export"))
	case m.Version != ExportVersion:
		return fail(ops.Newf(ops.CategoryUnsupported, "export format version %d is not supported (expected %d)", m.Version, ExportVersion))
	case m.Sandbox.Name == "" || m.Sandbox.Adapter == "":
		return fail(ops.New(ops.CategoryInvalidInput, "the export manifest is incomplete"))
	}
	return out, nil
}

func decodeManifest(r io.Reader) (*ExportManifest, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "reading "+ManifestName)
	}
	if len(data) > maxManifestBytes {
		return nil, ops.Newf(ops.CategoryInvalidInput, "the export manifest is above %d bytes", maxManifestBytes)
	}
	var m ExportManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the export manifest does not parse")
	}
	return &m, nil
}

// volumeReader reads a spool file from its start, whatever was read of it
// before.
func volumeReader(f *os.File) (io.Reader, error) {
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "the import spool file cannot be measured")
	}
	return io.NewSectionReader(f, 0, size), nil
}

// checkVolume validates a nested volume archive and returns its digest, the
// way the export computed it.
func checkVolume(f *os.File) (string, error) {
	r, err := volumeReader(f)
	if err != nil {
		return "", err
	}
	tw := tar.NewWriter(io.Discard)
	digest, err := walkVolume(r, "", tw)
	if err != nil {
		return "", err
	}
	return digest, tw.Close()
}

// volumeStream returns the volume archive of f rewritten for the extract
// of the backend, with every entry under base (the base name of the mount),
// as a stream. stop ends the writer, waits for it and returns what failed
// in it; a reader that stopped before the end is an error too, so a
// restore never ends with part of a volume unnoticed.
func volumeStream(f *os.File, base string) (r io.Reader, stop func() error, err error) {
	src, err := volumeReader(f)
	if err != nil {
		return nil, nil, err
	}
	pr, pw := io.Pipe()
	var werr error
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tw := tar.NewWriter(pw)
		_, werr = walkVolume(src, base, tw)
		if werr == nil {
			// An extractor may stop at the end-of-archive marker without
			// reading all of it; every entry was read by then.
			if err := tw.Close(); !errors.Is(err, errRestoreStopped) {
				werr = err
			}
		}
		_ = pw.CloseWithError(werr)
	}()
	return pr, func() error {
		_ = pr.CloseWithError(errRestoreStopped)
		<-finished
		if errors.Is(werr, errRestoreStopped) {
			return ops.New(ops.CategoryBackend, "the backend stopped reading a volume before its end")
		}
		return werr
	}, nil
}

// errRestoreStopped is what the writer of a volume stream sees when its
// reader stopped first.
var errRestoreStopped = errors.New("the restore stopped reading")

// walkVolume reads a nested volume archive and checks it: relative clean
// paths only; regular files up to MaxExportFileBytes, directories and
// links that stay inside the volume only. It writes what it accepts to tw,
// under base when base is not empty, with the permission bits only and the
// sandbox user as the owner, and returns the content digest the manifest
// records.
func walkVolume(r io.Reader, base string, tw *tar.Writer) (string, error) {
	tr := tar.NewReader(r)
	hash := sha256.New()
	// links holds the links the walk accepted. No later entry may sit at or
	// below one: a backend that extracts on the host follows a link it
	// wrote, and a chain of links, each harmless on its own (d/up -> ..,
	// d/up/esc -> ..), would carry a file out of the volume.
	links := map[string]bool{}
	kinds := map[string]byte{}
	throughLink := func(name string) bool {
		for p := name; p != "."; p = path.Dir(p) {
			if links[p] {
				return true
			}
		}
		return false
	}
	under := func(name string) string {
		if base == "" {
			return name
		}
		return base + "/" + name
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "a volume archive does not parse")
		}
		// A directory's name ends in a slash, in exports made so far in
		// two (pkg//); the name is the path without them.
		name := strings.TrimRight(hdr.Name, "/")
		if name == "" || name == "." || strings.HasPrefix(name, "/") || name == ".." || strings.HasPrefix(name, "../") || path.Clean(name) != name {
			return "", ops.Newf(ops.CategoryInvalidInput, "unsafe path %q in a volume archive", hdr.Name)
		}
		if throughLink(name) {
			return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds %q at or below a link it holds", hdr.Name)
		}
		// Each path holds one thing, and only a directory holds others: a
		// file or link over a directory, a directory over a file, or a
		// file used as a directory would fail the restore after the
		// sandbox exists.
		if prev, ok := kinds[name]; ok && (prev != tar.TypeDir || hdr.Typeflag != tar.TypeDir) {
			return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds %q twice", hdr.Name)
		}
		for p := path.Dir(name); p != "."; p = path.Dir(p) {
			if k, ok := kinds[p]; ok && k != tar.TypeDir {
				return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds %q below a file", hdr.Name)
			}
		}
		kinds[name] = hdr.Typeflag
		if sparse(hdr) {
			return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds a sparse file %q, which an export never writes", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := tw.WriteHeader(&tar.Header{Name: under(name) + "/", Mode: hdr.Mode & 0o777, Typeflag: tar.TypeDir, Uid: 1000, Gid: 1000}); err != nil {
				return "", err
			}
		case tar.TypeSymlink:
			// The export keeps only links that stay inside the volume; the
			// archive is checked again here, since it may come from anywhere.
			if !SafeVolumeLink(name, hdr.Linkname) {
				return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds a link that leaves the volume: %q -> %q", hdr.Name, hdr.Linkname)
			}
			// A target that runs through another link of the archive is
			// not refused: such links are a workspace's own (pnpm links to
			// links), and a running sandbox can make them in its volume
			// anyway. What matters is that nothing on the host writes
			// through a link, which the names above and the backend make
			// sure of.
			if err := tw.WriteHeader(&tar.Header{Name: under(name), Mode: hdr.Mode & 0o777, Typeflag: tar.TypeSymlink, Linkname: hdr.Linkname, Uid: 1000, Gid: 1000}); err != nil {
				return "", err
			}
			hash.Write([]byte(name))
			hash.Write([]byte("->" + hdr.Linkname))
			links[name] = true
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > MaxExportFileBytes {
				return "", ops.Newf(ops.CategoryInvalidInput, "%s is %d bytes in a volume archive, above the %d byte limit of a file", name, hdr.Size, MaxExportFileBytes)
			}
			// Permission bits only: an archive from elsewhere must not plant
			// a setuid, setgid or sticky file in the sandbox.
			if err := tw.WriteHeader(&tar.Header{Name: under(name), Mode: hdr.Mode & 0o777, Size: hdr.Size, Typeflag: tar.TypeReg, Uid: 1000, Gid: 1000}); err != nil {
				return "", err
			}
			hash.Write([]byte(name))
			// The archive reader delivers exactly the declared size or an
			// error, so a short entry cannot pass.
			if _, err := io.Copy(io.MultiWriter(tw, hash), tr); err != nil { //nolint:gosec // G110: bounded by the size checked above, which the reader enforces
				return "", ops.Wrap(ops.CategoryInvalidInput, err, "reading "+name)
			}
		default:
			return "", ops.Newf(ops.CategoryInvalidInput, "a volume archive holds an entry that is not a regular file, directory or link: %q", hdr.Name)
		}
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}

// mountBase is the name the extract of the backend expects as the first
// component of every entry for mount.
func mountBase(mount string) string {
	return path.Base(mount)
}
