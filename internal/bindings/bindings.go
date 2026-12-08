// Package bindings keeps the operator's folder-to-project bindings
// (ADR-0018 D1). A binding is the operator's own choice on their own host,
// stored outside every repository: `smith project use NAME` in a folder makes
// commands run there act on that project. The repository never decides it,
// because repository content is untrusted (ADR-0012).
package bindings

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// SchemaVersion is the version of the bindings file.
const SchemaVersion = 1

// Entry binds one directory, and everything below it, to a project on one
// control endpoint. Remote is the `--remote` name the binding was made
// under; empty means the local daemon.
type Entry struct {
	Dir     string `yaml:"dir" json:"dir"`
	Project string `yaml:"project" json:"project"`
	Remote  string `yaml:"remote,omitempty" json:"remote,omitempty"`
}

// File is the bindings document.
type File struct {
	SchemaVersion int     `yaml:"schema_version"`
	Bindings      []Entry `yaml:"bindings"`
}

// DefaultPath is SMITH_BINDINGS, else $XDG_CONFIG_HOME/smith/bindings.yaml,
// else ~/.config/smith/bindings.yaml: next to the remotes registry.
func DefaultPath() string {
	if p := os.Getenv("SMITH_BINDINGS"); p != "" {
		return p
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, paths.DirName, "bindings.yaml")
}

// Load reads the bindings file; a missing file is an empty set.
func Load(path string) (*File, error) {
	f := &File{SchemaVersion: SchemaVersion}
	if path == "" {
		return nil, ops.New(ops.CategoryPrecondition, "cannot locate the bindings file: no home directory").
			WithRemediation("set SMITH_BINDINGS or XDG_CONFIG_HOME")
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return f, nil
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the bindings file "+path)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	// An empty document decodes as io.EOF and means no bindings.
	if err := dec.Decode(f); err != nil && !errors.Is(err, io.EOF) {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "bindings file "+path+" does not parse: "+err.Error()).
			WithRemediation("fix or remove " + path + "; `smith project use NAME` writes it again")
	}
	if f.SchemaVersion != SchemaVersion {
		return nil, ops.Newf(ops.CategoryInvalidInput, "bindings file %s has schema_version %d, expected %d", path, f.SchemaVersion, SchemaVersion)
	}
	for _, e := range f.Bindings {
		if !filepath.IsAbs(e.Dir) || filepath.Clean(e.Dir) != e.Dir || e.Project == "" {
			return nil, ops.Newf(ops.CategoryInvalidInput, "bindings file %s has an invalid entry (dir %q, project %q)", path, e.Dir, e.Project).
				WithRemediation("every entry needs an absolute, clean dir and a project name")
		}
	}
	return f, nil
}

// Save writes the file atomically with mode 0600, creating its directory
// with 0700 when missing. Entries are kept sorted by directory and remote so
// the file diffs cleanly.
func (f *File) Save(path string) error {
	if path == "" {
		return ops.New(ops.CategoryPrecondition, "cannot locate the bindings file: no home directory")
	}
	sort.Slice(f.Bindings, func(i, j int) bool {
		if f.Bindings[i].Dir != f.Bindings[j].Dir {
			return f.Bindings[i].Dir < f.Bindings[j].Dir
		}
		return f.Bindings[i].Remote < f.Bindings[j].Remote
	})
	f.SchemaVersion = SchemaVersion
	data, err := yaml.Marshal(f)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "bindings are not serializable")
	}
	header := "# Folder-to-project bindings of the smith CLI (ADR-0018). Written by\n# `smith project use`; each entry applies to its dir and every folder below it.\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(path))
	}
	if err := atomicfile.Write(path, append([]byte(header), data...), 0o600); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write the bindings file "+path)
	}
	return nil
}

// CanonicalDir makes dir absolute and resolves symbolic links, so a folder
// reached through a link matches its binding.
func CanonicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot resolve "+dir)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot resolve "+dir)
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+dir)
	}
	if !info.IsDir() {
		return "", ops.Newf(ops.CategoryInvalidInput, "%s is not a directory", dir)
	}
	return filepath.Clean(real), nil
}

// Set binds dir under remote to project, replacing an existing binding of
// the same dir and remote. It returns the project the dir was bound to
// before, or "".
func (f *File) Set(dir, project, remote string) (previous string) {
	for i, e := range f.Bindings {
		if e.Dir == dir && e.Remote == remote {
			previous = e.Project
			f.Bindings[i].Project = project
			return previous
		}
	}
	f.Bindings = append(f.Bindings, Entry{Dir: dir, Project: project, Remote: remote})
	return ""
}

// Clear removes the binding of exactly dir under remote and reports whether
// there was one. A binding of a parent folder is not touched.
func (f *File) Clear(dir, remote string) (Entry, bool) {
	for i, e := range f.Bindings {
		if e.Dir == dir && e.Remote == remote {
			f.Bindings = append(f.Bindings[:i], f.Bindings[i+1:]...)
			return e, true
		}
	}
	return Entry{}, false
}

// Lookup returns the binding that applies to dir under remote: the entry
// whose dir is dir itself or its closest ancestor, compared by whole path
// components (/a/b applies to /a/b/c but not to /a/bc).
func (f *File) Lookup(dir, remote string) (Entry, bool) {
	var best Entry
	found := false
	for _, e := range f.Bindings {
		if e.Remote != remote || !within(dir, e.Dir) {
			continue
		}
		if !found || len(e.Dir) > len(best.Dir) {
			best, found = e, true
		}
	}
	return best, found
}

// within reports whether dir is base or lies below it.
func within(dir, base string) bool {
	if dir == base || base == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(dir, base+string(filepath.Separator))
}
