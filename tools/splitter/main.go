// Command splitter moves top-level declarations of a Go file into other
// files of the same package, as a pure move: no declaration is rewritten
// and the order of the declarations is kept. It was written for the file
// splits of T-0020 (docs/tickets/README.md).
//
// Usage:
//
//	go run ./tools/splitter list FILE
//	go run ./tools/splitter move FILE MAPPING
//
// list prints one line per declaration: first line, last line, line count,
// kind (func, method, type, var, const) and name; a method is named
// Receiver.Name. move reads MAPPING, a file of "name<TAB>target" lines
// (blank lines and # comments are skipped), where target is a file name in
// the directory of FILE. Every named declaration moves to its target in the
// original order; the others stay. A target that does not exist gets the
// package clause and the import block of FILE; a target that exists keeps
// its content and takes the moved declarations at its end, under the union
// of both import lists. The segment of a declaration runs from the end of
// the previous declaration to the end of its own last line, so doc comments,
// section banners and trailing comments travel with the declaration below
// or beside them.
//
// Imports are copied, not computed: run the formatter afterwards to drop
// the unused ones from every touched file (`golangci-lint fmt`, which runs
// gofmt and goimports as configured in .golangci.yml), then build and test.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// decl is one top-level declaration of the source file with the byte
// range of its segment.
type decl struct {
	name       string
	kind       string
	start, end int // byte offsets of the segment in the source
	line, last int // first and last line of the declaration itself
}

// parsed is a source file with its declarations in order.
type parsed struct {
	src    []byte
	header int // end offset of the package clause and the imports
	decls  []decl
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "splitter:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "list":
		return list(args[1], os.Stdout)
	case len(args) == 3 && args[0] == "move":
		return move(args[1], args[2], os.Stdout)
	default:
		return errors.New("usage: splitter list FILE | splitter move FILE MAPPING")
	}
}

// list prints the declarations of path, one per line.
func list(path string, out io.Writer) error {
	p, err := load(path)
	if err != nil {
		return err
	}
	for _, d := range p.decls {
		fmt.Fprintf(out, "%d\t%d\t%d\t%s\t%s\n", d.line, d.last, d.last-d.line+1, d.kind, d.name)
	}
	return nil
}

// declName returns the name and the kind of a declaration. A method is
// named Receiver.Name; a grouped type, var or const declaration is named
// after its first spec.
func declName(d ast.Decl) (name, kind string) {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) > 0 {
			t := x.Recv.List[0].Type
			if s, ok := t.(*ast.StarExpr); ok {
				t = s.X
			}
			if id, ok := t.(*ast.Ident); ok {
				return id.Name + "." + x.Name.Name, "method"
			}
		}
		return x.Name.Name, "func"
	case *ast.GenDecl:
		kind := x.Tok.String()
		if len(x.Specs) == 0 {
			return "?", kind
		}
		switch s := x.Specs[0].(type) {
		case *ast.TypeSpec:
			return s.Name.Name, kind
		case *ast.ValueSpec:
			if len(s.Names) > 0 {
				return s.Names[0].Name, kind
			}
		}
	}
	return "?", "?"
}

// load parses path and cuts it into the header and one segment per
// declaration.
func load(path string) (*parsed, error) {
	src, err := os.ReadFile(path) //nolint:gosec // G703: the path is the operator's own argument to a development tool
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	p := &parsed{src: src, header: headerEnd(fset, f)}
	prev := p.header
	for _, d := range f.Decls {
		if isImport(d) {
			continue
		}
		name, kind := declName(d)
		end := fset.Position(d.End()).Offset
		// Take the rest of the line (a trailing comment) and its newline.
		for end < len(src) && src[end] != '\n' {
			end++
		}
		if end < len(src) {
			end++
		}
		p.decls = append(p.decls, decl{name: name, kind: kind, start: prev, end: end,
			line: fset.Position(d.Pos()).Line, last: fset.Position(d.End()).Line})
		prev = end
	}
	return p, nil
}

func isImport(d ast.Decl) bool {
	g, ok := d.(*ast.GenDecl)
	return ok && g.Tok == token.IMPORT
}

// headerEnd is the offset after the last import declaration, or after the
// package name when the file imports nothing.
func headerEnd(fset *token.FileSet, f *ast.File) int {
	end := fset.Position(f.Name.End()).Offset
	for _, d := range f.Decls {
		if isImport(d) {
			end = fset.Position(d.End()).Offset
		}
	}
	return end
}

// readMapping returns the target of every named declaration and the
// targets in the order of their first mention.
func readMapping(path string) (targets map[string]string, order []string, err error) {
	mf, err := os.Open(path) //nolint:gosec // G703: the path is the operator's own argument to a development tool
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = mf.Close() }()
	targets = map[string]string{}
	sc := bufio.NewScanner(mf)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, target, ok := strings.Cut(line, "\t")
		if !ok || name == "" || target == "" || strings.Contains(target, "\t") {
			return nil, nil, fmt.Errorf("%s: bad mapping line %q, want name<TAB>target", path, line)
		}
		if _, seen := targets[name]; seen {
			return nil, nil, fmt.Errorf("%s: %s is mapped twice", path, name)
		}
		if filepath.Base(target) != target {
			return nil, nil, fmt.Errorf("%s: target %q must be a file name, not a path", path, target)
		}
		targets[name] = target
		known := false
		for _, o := range order {
			known = known || o == target
		}
		if !known {
			order = append(order, target)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	return targets, order, nil
}

// move carries the declarations named in mapping out of path into their
// targets and rewrites path without them.
func move(path, mapping string, out io.Writer) error {
	p, err := load(path)
	if err != nil {
		return err
	}
	targets, order, err := readMapping(mapping)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, d := range p.decls {
		if seen[d.name] {
			return fmt.Errorf("%s: declaration name %s is not unique in the file", path, d.name)
		}
		seen[d.name] = true
	}
	for name := range targets {
		if !seen[name] {
			return fmt.Errorf("%s: mapping names a declaration the file does not have: %s", mapping, name)
		}
	}
	head := p.src[:p.header]
	moved := map[string]*bytes.Buffer{}
	var rest bytes.Buffer
	rest.Write(head)
	for _, d := range p.decls {
		t, ok := targets[d.name]
		if !ok {
			rest.Write(p.src[d.start:d.end])
			continue
		}
		b := moved[t]
		if b == nil {
			b = &bytes.Buffer{}
			moved[t] = b
		}
		b.Write(p.src[d.start:d.end])
	}
	dir := filepath.Dir(path)
	for _, t := range order {
		target := filepath.Join(dir, t)
		if target == path {
			return fmt.Errorf("%s: target %s is the source file", mapping, t)
		}
		var content []byte
		var verb string
		if _, err := os.Stat(target); err == nil { //nolint:gosec // G703: the target is a bare file name, checked in readMapping, under the source file's directory
			content, err = appendTo(target, p.src, moved[t].Bytes())
			if err != nil {
				return err
			}
			verb = "appended to"
		} else {
			// A segment starts with the blank line that followed the previous
			// declaration; the header supplies that line itself, so the new
			// file reads the same whichever declaration comes first.
			content = append(append([]byte{}, head...), "\n\n"...)
			content = append(content, bytes.TrimLeft(moved[t].Bytes(), "\n")...)
			verb = "wrote"
		}
		if err := os.WriteFile(target, content, 0o644); err != nil { //nolint:gosec // G703: the target is a bare file name, checked in readMapping, under the source file's directory
			return err
		}
		fmt.Fprintln(out, verb, target)
	}
	if err := os.WriteFile(path, rest.Bytes(), 0o644); err != nil { //nolint:gosec // G703: the path is the operator's own argument to a development tool
		return err
	}
	fmt.Fprintln(out, "rewrote", path)
	return nil
}

// importSpecs returns the import specs of a file as source text.
func importSpecs(fset *token.FileSet, f *ast.File, src []byte) []string {
	var out []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		for _, s := range g.Specs {
			out = append(out, string(src[fset.Position(s.Pos()).Offset:fset.Position(s.End()).Offset]))
		}
	}
	return out
}

// appendTo returns the content of target with the union of its imports
// and those of src, its own declarations, and the moved segments after
// them.
func appendTo(target string, src, moved []byte) ([]byte, error) {
	tgtSrc, err := os.ReadFile(target) //nolint:gosec // G703: the target is a bare file name, checked in readMapping, under the source file's directory
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	tf, err := parser.ParseFile(fset, target, tgtSrc, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	sf, err := parser.ParseFile(fset, "source.go", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var specs []string
	for _, s := range append(importSpecs(fset, tf, tgtSrc), importSpecs(fset, sf, src)...) {
		if !seen[s] {
			seen[s] = true
			specs = append(specs, s)
		}
	}
	packageEnd := fset.Position(tf.Name.End()).Offset
	var b bytes.Buffer
	b.Write(tgtSrc[:packageEnd])
	if len(specs) > 0 {
		b.WriteString("\n\nimport (\n")
		for _, s := range specs {
			b.WriteString("\t" + s + "\n")
		}
		b.WriteString(")")
	}
	b.Write(tgtSrc[headerEnd(fset, tf):])
	b.Write(moved)
	return b.Bytes(), nil
}
