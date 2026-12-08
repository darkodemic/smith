// Package toolsgen keeps the tools generations of the VM backend (ADR-0037
// D7, ADR-0027 amendment of 2026-10-30): Claude Code, Codex CLI, Herdr and
// herdr-core as verified executables under <state>/tools/<generation>/, with a
// manifest, and a `current` link that moves atomically. A guest gets the
// generation its run was provisioned with as a read-only virtiofs share at
// /opt/smith-tools, where the image's /usr/local/bin links point; a new
// generation reaches a sandbox at its next start, as a refreshed container
// image does.
package toolsgen

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/imagerefresh"
	"github.com/darkodemic/smith/internal/ops"
)

const (
	// ManifestFile describes one generation.
	ManifestFile = "manifest.json"
	// CurrentLink is the link in the tools directory that names the
	// generation new runs get.
	CurrentLink = "current"
	// SchemaVersion of the manifest.
	SchemaVersion = 1
	// KeepPrevious is how many generations before the current one a prune
	// keeps, so that a sandbox restarted right after a refresh has the one
	// it ran on (the same rule as imagerefresh.KeepPrevious).
	KeepPrevious = 1
)

// Manifest is what a generation records about itself.
type Manifest struct {
	SchemaVersion int                  `json:"schema_version"`
	Generation    string               `json:"generation"`
	CreatedAt     time.Time            `json:"created_at"`
	Components    map[string]Component `json:"components"`
}

// Component is one executable of a generation.
type Component struct {
	Version string `json:"version"`
	// File is the executable's name in the generation (claude, codex,
	// herdr, herdr-core), SHA256 its hash, URL and Verified what the refresh fetched
	// and checked (imagerefresh.Release).
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	URL      string `json:"url,omitempty"`
	Verified string `json:"verified,omitempty"`
	// Companions are the release's further executables, by the name they
	// have in the generation and under /usr/local/bin (Codex's code-mode
	// host, imagerefresh.Release.Companions).
	Companions map[string]Companion `json:"companions,omitempty"`
}

// Companion is one further executable of a component in a generation.
type Companion struct {
	SHA256 string `json:"sha256"`
	URL    string `json:"url,omitempty"`
}

// Versions returns the components' versions by name.
func (m *Manifest) Versions() map[string]string {
	out := map[string]string{}
	for name, c := range m.Components {
		out[name] = c.Version
	}
	return out
}

// Current reads the manifest of the current generation under dir, with the
// generation's directory; a missing link is a NotFound error.
func Current(dir string) (*Manifest, string, error) {
	target, err := os.Readlink(filepath.Join(dir, CurrentLink))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ops.New(ops.CategoryNotFound, "no tools generation under "+dir).
				WithRemediation("`smith image refresh` builds the first generation")
		}
		return nil, "", ops.Wrap(ops.CategoryBackend, err, "cannot read "+filepath.Join(dir, CurrentLink))
	}
	gen := filepath.Join(dir, filepath.Base(target))
	m, err := Read(gen)
	if err != nil {
		return nil, "", err
	}
	return m, gen, nil
}

// Read reads the manifest of one generation directory.
func Read(gen string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(gen, ManifestFile))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read the tools generation "+gen)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "tools generation manifest "+gen+" does not parse")
	}
	if m.SchemaVersion != SchemaVersion {
		return nil, ops.Newf(ops.CategoryBackend, "tools generation %s has schema %d, this smithd reads %d", gen, m.SchemaVersion, SchemaVersion)
	}
	return &m, nil
}

// Result is what Build did.
type Result struct {
	// Built is false when the current generation already holds exactly
	// these executables, in which case Generation names it.
	Built      bool
	Generation string
	Dir        string
	Manifest   *Manifest
}

// Build makes a generation from the verified releases (by component name)
// under dir and points current at it, unless the current generation
// already holds the same executables. The generation directory is written
// complete under a temporary name first, then renamed, then the link is
// replaced, so a reader sees either the old or the new generation.
func Build(dir string, releases map[string]*imagerefresh.Release, now time.Time) (Result, error) {
	if len(releases) == 0 {
		return Result{}, ops.New(ops.CategoryInvalidInput, "a tools generation needs at least one release")
	}
	components := map[string]Component{}
	for name, rel := range releases {
		if rel == nil || rel.Binary == "" || rel.BinarySHA256 == "" {
			return Result{}, ops.New(ops.CategoryInvalidInput, "release of "+name+" carries no verified executable")
		}
		c := Component{Version: rel.Version, File: imagerefresh.ExecutableName(name), SHA256: rel.BinarySHA256, URL: rel.URL, Verified: rel.Verified}
		for cname, cf := range rel.Companions {
			if cf.Binary == "" || cf.BinarySHA256 == "" {
				return Result{}, ops.New(ops.CategoryInvalidInput, "release of "+name+" carries no verified executable for its companion "+cname)
			}
			if c.Companions == nil {
				c.Companions = map[string]Companion{}
			}
			c.Companions[cname] = Companion{SHA256: cf.BinarySHA256, URL: cf.URL}
		}
		components[name] = c
	}
	if cur, gen, err := Current(dir); err == nil && sameExecutables(cur.Components, components) {
		return Result{Generation: cur.Generation, Dir: gen, Manifest: cur}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Result{}, ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	name := now.UTC().Format("20060102T150405Z")
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d", now.UTC().Format("20060102T150405Z"), i)
	}
	tmp := filepath.Join(dir, "."+name+".tmp")
	_ = os.RemoveAll(tmp)
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return Result{}, ops.Wrap(ops.CategoryBackend, err, "cannot create "+tmp)
	}
	fail := func(err error) (Result, error) {
		_ = os.RemoveAll(tmp)
		return Result{}, err
	}
	for name, rel := range releases {
		if err := copyExecutable(rel.Binary, filepath.Join(tmp, components[name].File)); err != nil {
			return fail(err)
		}
		for cname, cf := range rel.Companions {
			if err := copyExecutable(cf.Binary, filepath.Join(tmp, cname)); err != nil {
				return fail(err)
			}
		}
	}
	m := &Manifest{SchemaVersion: SchemaVersion, Generation: name, CreatedAt: now.UTC(), Components: components}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fail(ops.Wrap(ops.CategoryInternal, err, "manifest"))
	}
	if err := os.WriteFile(filepath.Join(tmp, ManifestFile), append(data, '\n'), 0o644); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot write the manifest"))
	}
	gen := filepath.Join(dir, name)
	if err := os.Rename(tmp, gen); err != nil {
		return fail(ops.Wrap(ops.CategoryBackend, err, "cannot place the generation"))
	}
	if err := setCurrent(dir, name); err != nil {
		_ = os.RemoveAll(gen)
		return Result{}, err
	}
	return Result{Built: true, Generation: name, Dir: gen, Manifest: m}, nil
}

// setCurrent points the current link at gen atomically: a new link under a
// temporary name is renamed over the old one. A directory left where the
// link belongs (an empty placeholder) is removed first.
func setCurrent(dir, gen string) error {
	link := filepath.Join(dir, CurrentLink)
	if st, err := os.Lstat(link); err == nil && st.IsDir() {
		if err := os.Remove(link); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "a directory stands where the current link belongs: "+link)
		}
	}
	tmp := filepath.Join(dir, "."+CurrentLink+".tmp")
	_ = os.Remove(tmp)
	if err := os.Symlink(gen, tmp); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot link the generation")
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryBackend, err, "cannot switch the current generation")
	}
	return nil
}

func sameExecutables(a, b map[string]Component) bool {
	if len(a) != len(b) {
		return false
	}
	for name, c := range a {
		o, ok := b[name]
		if !ok || o.SHA256 != c.SHA256 || o.File != c.File || len(o.Companions) != len(c.Companions) {
			return false
		}
		for cname, cc := range c.Companions {
			if oc, ok := o.Companions[cname]; !ok || oc.SHA256 != cc.SHA256 {
				return false
			}
		}
	}
	return true
}

// copyExecutable copies src to dst with mode 0755.
func copyExecutable(src, dst string) error {
	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot read the verified executable "+src)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(filepath.Clean(dst), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return ops.Wrap(ops.CategoryBackend, err, "cannot copy "+src)
	}
	return out.Close()
}

// List returns the generation names under dir, newest first by name (the
// names are UTC timestamps).
func List(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list "+dir)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// Prune removes the generations nobody needs: never the current one, never
// one a live run uses (inUse answers by generation name), and the keep
// newest of the rest stay as well. It returns what it removed.
func Prune(dir string, keep int, inUse func(gen string) bool) ([]string, error) {
	gens, err := List(dir)
	if err != nil {
		return nil, err
	}
	current := ""
	if target, err := os.Readlink(filepath.Join(dir, CurrentLink)); err == nil {
		current = filepath.Base(target)
	}
	var removed []string
	kept := 0
	for _, g := range gens {
		if g == current || (inUse != nil && inUse(g)) {
			continue
		}
		if kept < keep {
			kept++
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, g)); err != nil {
			return removed, ops.Wrap(ops.CategoryBackend, err, "cannot remove the tools generation "+g)
		}
		removed = append(removed, g)
	}
	return removed, nil
}
