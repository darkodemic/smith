// Package transfer holds the transport-independent rules of `smith put` and
// `smith get` (ADR-0016): which sandbox paths may be written or read, how a
// path is carried in an sftp batch script, how an `ls -l` listing from the
// sandbox is read back, and how downloaded content is checked before it is
// allowed to stay on the host. Nothing in here opens a connection; the CLI
// composes these pieces around the system sftp client.
package transfer

import (
	"path"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/darkodemic/smith/internal/ops"
)

// Roots a transfer may touch inside the sandbox. Everything else is refused
// before any connection is made (ADR-0016, decision 1).
const (
	WorkspaceRoot = "/workspace"
	HomeRoot      = "/home/dev"
)

// Limits on remote path length, taken from the usual Linux filesystem
// bounds so that a path the sandbox cannot hold fails here with a clear
// message instead of half way through a batch.
const (
	maxPathBytes      = 4096
	maxComponentBytes = 255
)

// roots lists the allowed roots in the order they are reported.
var roots = []string{WorkspaceRoot, HomeRoot}

// RemotePath is a validated absolute path inside the sandbox.
type RemotePath struct {
	// Path is the cleaned absolute path.
	Path string
	// DirIntent is true when the operator wrote the path with a trailing
	// slash or named a root directory itself, which means "inside this
	// directory" rather than "this exact name".
	DirIntent bool
}

// Base returns the last path element.
func (r RemotePath) Base() string { return path.Base(r.Path) }

// Parent returns the containing directory ("/" for a root).
func (r RemotePath) Parent() string { return path.Dir(r.Path) }

// IsRoot reports whether the path is one of the allowed roots itself.
func (r RemotePath) IsRoot() bool {
	for _, root := range roots {
		if r.Path == root {
			return true
		}
	}
	return false
}

// ResolveRemote turns operator input into a sandbox path. A relative path is
// taken under /workspace; an absolute path must lie under /workspace or
// /home/dev. Empty input, `..` segments, NUL and control characters are
// refused, and so are the characters the sftp batch grammar cannot carry
// literally (see CheckPathText).
func ResolveRemote(input string) (RemotePath, error) {
	if input == "" {
		return RemotePath{}, ops.New(ops.CategoryInvalidInput, "sandbox path must not be empty")
	}
	if err := CheckPathText(input); err != nil {
		return RemotePath{}, err
	}
	for _, seg := range strings.Split(input, "/") {
		if seg == ".." {
			return RemotePath{}, ops.New(ops.CategoryInvalidInput, "sandbox path must not contain `..` segments: "+input).
				WithRemediation("name the target directly, relative to /workspace or as an absolute path under /workspace or /home/dev")
		}
	}
	dirIntent := strings.HasSuffix(input, "/")
	var abs string
	if path.IsAbs(input) {
		abs = path.Clean(input)
	} else {
		abs = path.Join(WorkspaceRoot, input)
	}
	if !underAllowedRoot(abs) {
		return RemotePath{}, ops.New(ops.CategoryInvalidInput, "sandbox path "+abs+" is outside /workspace and /home/dev").
			WithRemediation("transfers only touch the sandbox workspace and the dev home; write the path relative to /workspace, or absolute under /workspace or /home/dev")
	}
	if len(abs) > maxPathBytes {
		return RemotePath{}, ops.New(ops.CategoryInvalidInput, "sandbox path is longer than the filesystem allows")
	}
	for _, seg := range strings.Split(abs, "/") {
		if len(seg) > maxComponentBytes {
			return RemotePath{}, ops.New(ops.CategoryInvalidInput, "sandbox path component is longer than 255 bytes: "+seg)
		}
	}
	r := RemotePath{Path: abs, DirIntent: dirIntent}
	if r.IsRoot() {
		r.DirIntent = true
	}
	return r, nil
}

// underAllowedRoot reports whether a cleaned absolute path is one of the
// roots or lies below one of them.
func underAllowedRoot(abs string) bool {
	for _, root := range roots {
		if abs == root || strings.HasPrefix(abs, root+"/") {
			return true
		}
	}
	return false
}

// CheckPathText refuses text that cannot travel through an sftp batch
// script as a literal path: NUL and other control characters would break
// the line-oriented script, a backslash is an escape in both the batch
// parser and glob(3), and `*`, `?`, `[`, `{`, `}` are glob or brace
// patterns that sftp expands for some commands and not for others. The
// same rule applies to local paths, because they too are written into the
// script. Invalid UTF-8 is refused so that the listing sent back by the
// sandbox can be matched byte for byte.
func CheckPathText(p string) error {
	if !utf8.ValidString(p) {
		return ops.New(ops.CategoryInvalidInput, "path is not valid UTF-8")
	}
	for _, r := range p {
		switch {
		case r == 0:
			return ops.New(ops.CategoryInvalidInput, "path contains a NUL byte")
		case r < 0x20 || r == 0x7f:
			return ops.New(ops.CategoryInvalidInput, "path contains a control character")
		case strings.ContainsRune(`\*?[{}`, r):
			return ops.Newf(ops.CategoryInvalidInput, "path %q contains %q, which the sftp batch grammar cannot carry literally", p, r).
				WithRemediation(`rename the file so that it has none of \ * ? [ { } and retry`)
		}
	}
	return nil
}

// Ancestors lists the directories strictly between the allowed root and the
// given absolute path, shallowest first. They are the candidates for
// `mkdir` before a `put`; the root itself always exists in the sandbox.
func Ancestors(abs string) []string {
	var out []string
	for _, root := range roots {
		if !strings.HasPrefix(abs, root+"/") {
			continue
		}
		rel := strings.TrimPrefix(abs, root+"/")
		segs := strings.Split(rel, "/")
		cur := root
		for _, seg := range segs[:len(segs)-1] {
			cur = cur + "/" + seg
			out = append(out, cur)
		}
	}
	return out
}

// AncestorParents lists the directories whose listings show every
// ancestor of abs as an entry: the parent of each ancestor, the root
// included. Listing them lets LinkedAncestor see a symbolic link anywhere on
// the path, not only at its last component.
func AncestorParents(abs string) []string {
	var out []string
	for _, anc := range Ancestors(abs) {
		out = append(out, parentOf(anc))
	}
	return out
}

func parentOf(abs string) string {
	i := strings.LastIndex(abs, "/")
	if i <= 0 {
		return "/"
	}
	return abs[:i]
}

// LinkedAncestor returns the first ancestor of abs that the listings show
// as a symbolic link, or "" when none is. The SFTP server follows a link on
// the path, so a transfer to or from a path under one would read or write
// wherever the link points; the listing of each ancestor's parent is the
// one view that shows the link as a link.
func LinkedAncestor(listings map[string]Listing, abs string) string {
	for _, anc := range Ancestors(abs) {
		parent, ok := listings[parentOf(anc)]
		if !ok {
			continue
		}
		if e, ok := parent.Lookup(anc[strings.LastIndex(anc, "/")+1:]); ok && e.Kind == KindSymlink {
			return anc
		}
	}
	return ""
}

// SortedUnique returns the distinct strings of in, sorted so that a parent
// precedes its children when the strings are paths.
func SortedUnique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
