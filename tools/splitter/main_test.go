package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const source = `// Package p is the fixture.
package p

import (
	"fmt"
	"strings"
)

// Kept stays in the source file.
type Kept struct{}

// ---- Section A ----

// A is moved to a new file with its banner above.
func A() { fmt.Println("a") }

// B is appended to a file that exists.
func (k *Kept) B() string { return strings.ToUpper("b") } // trailing comment travels
`

const existing = `package p

import (
	"os"
	"strings"
)

// C was here before.
func C() { _, _ = os.Stat(strings.TrimSpace(" c ")) }
`

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMoveCarriesTheSegmentsAndMergesImportsIntoAnExistingTarget(t *testing.T) {
	dir := t.TempDir()
	src := write(t, dir, "a.go", source)
	write(t, dir, "c.go", existing)
	mapping := write(t, dir, "map.tsv", "# A gets its own file, B joins c.go.\nA\tnew.go\nKept.B\tc.go\n")

	if err := move(src, mapping, io.Discard); err != nil {
		t.Fatal(err)
	}

	rest := read(t, src)
	want := "// Package p is the fixture.\npackage p\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\n// Kept stays in the source file.\ntype Kept struct{}\n"
	if rest != want {
		t.Errorf("source after the move:\n%s\nwant:\n%s", rest, want)
	}

	created := read(t, filepath.Join(dir, "new.go"))
	want = "// Package p is the fixture.\npackage p\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\n// ---- Section A ----\n\n// A is moved to a new file with its banner above.\nfunc A() { fmt.Println(\"a\") }\n"
	if created != want {
		t.Errorf("new target:\n%s\nwant:\n%s", created, want)
	}

	appended := read(t, filepath.Join(dir, "c.go"))
	want = "package p\n\nimport (\n\t\"os\"\n\t\"strings\"\n\t\"fmt\"\n)\n\n// C was here before.\nfunc C() { _, _ = os.Stat(strings.TrimSpace(\" c \")) }\n\n// B is appended to a file that exists.\nfunc (k *Kept) B() string { return strings.ToUpper(\"b\") } // trailing comment travels\n"
	if appended != want {
		t.Errorf("existing target:\n%s\nwant:\n%s", appended, want)
	}
}

func TestMoveRefusesAMappingTheFileCannotSatisfy(t *testing.T) {
	cases := map[string]struct {
		mapping string
		want    string
	}{
		"unknown declaration":  {"Nope\tnew.go\n", "does not have: Nope"},
		"mapped twice":         {"A\tx.go\nA\ty.go\n", "mapped twice"},
		"target is a path":     {"A\tsub/x.go\n", "must be a file name"},
		"target is the source": {"A\ta.go\n", "is the source file"},
		"no tab":               {"A new.go\n", "bad mapping line"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			src := write(t, dir, "a.go", source)
			mapping := write(t, dir, "map.tsv", tc.mapping)
			err := move(src, mapping, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want one containing %q", err, tc.want)
			}
			if read(t, src) != source {
				t.Error("the source file was rewritten although the mapping was refused")
			}
		})
	}
}

func TestListNamesMethodsByReceiver(t *testing.T) {
	dir := t.TempDir()
	src := write(t, dir, "a.go", source)
	p, err := load(src)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range p.decls {
		names = append(names, d.kind+" "+d.name)
	}
	got := strings.Join(names, ", ")
	if want := "type Kept, func A, method Kept.B"; got != want {
		t.Errorf("declarations %q, want %q", got, want)
	}
}
