package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestResolveRemoteAcceptsWorkspaceRelativeAndAllowedAbsolutePaths(t *testing.T) {
	cases := []struct {
		in        string
		want      string
		dirIntent bool
	}{
		{"api/.env", "/workspace/api/.env", false},
		{"./api/.env", "/workspace/api/.env", false},
		{"build/", "/workspace/build", true},
		{".", "/workspace", true},
		{"/workspace/x", "/workspace/x", false},
		{"/workspace", "/workspace", true},
		{"/workspace/", "/workspace", true},
		{"/home/dev/.config/app.toml", "/home/dev/.config/app.toml", false},
		{"/home/dev", "/home/dev", true},
		{"file with spaces.txt", "/workspace/file with spaces.txt", false},
		{`quo"te.txt`, `/workspace/quo"te.txt`, false},
		{"ünï.txt", "/workspace/ünï.txt", false},
		{"a//b", "/workspace/a/b", false},
	}
	for _, tc := range cases {
		got, err := ResolveRemote(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if got.Path != tc.want || got.DirIntent != tc.dirIntent {
			t.Fatalf("%q = %+v, want %s dir=%v", tc.in, got, tc.want, tc.dirIntent)
		}
	}
}

func TestResolveRemoteRejectsEverythingOutsideTheRoots(t *testing.T) {
	bad := map[string]string{
		"":                           "empty",
		"/etc/x":                     "outside",
		"/":                          "outside",
		"/home":                      "outside",
		"/home/dev2/x":               "outside",
		"/home/devil":                "outside",
		"/workspace2/x":              "outside",
		"/workspaces":                "outside",
		"../etc/passwd":              "..",
		"a/../../etc":                "..",
		"/workspace/../etc/passwd":   "..",
		"..":                         "..",
		"a/..":                       "..",
		"nul\x00byte":                "NUL",
		"new\nline":                  "control",
		"tab\there":                  "control",
		"glob*":                      "cannot carry",
		"what?":                      "cannot carry",
		"br[a]cket":                  "cannot carry",
		"br{a,b}ce":                  "cannot carry",
		`back\slash`:                 "cannot carry",
		"bad\xff\xfeutf8":            "UTF-8",
		strings.Repeat("a", 256):     "255 bytes",
		strings.Repeat("a/", 2100):   "longer",
		"/home/dev/../../etc/shadow": "..",
	}
	for in, want := range bad {
		_, err := ResolveRemote(in)
		if err == nil {
			t.Fatalf("%q accepted", in)
		}
		if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v (want %q)", in, err, want)
		}
	}
}

func TestAncestorsStopAtTheRoot(t *testing.T) {
	if got := Ancestors("/workspace/a/b/c.txt"); strings.Join(got, ",") != "/workspace/a,/workspace/a/b" {
		t.Fatalf("Ancestors = %v", got)
	}
	if got := Ancestors("/workspace/x"); len(got) != 0 {
		t.Fatalf("Ancestors of a direct child = %v", got)
	}
	if got := Ancestors("/home/dev/.config/app/x.toml"); strings.Join(got, ",") != "/home/dev/.config,/home/dev/.config/app" {
		t.Fatalf("Ancestors = %v", got)
	}
	if got := Ancestors("/workspace"); len(got) != 0 {
		t.Fatalf("Ancestors of the root = %v", got)
	}
	if got := SortedUnique([]string{"/b", "/a/c", "/a", "/a", "/a/c"}); strings.Join(got, ",") != "/a,/a/c,/b" {
		t.Fatalf("SortedUnique = %v", got)
	}
}

func TestQuoteEscapesOnlyDoubleQuotes(t *testing.T) {
	cases := map[string]string{
		"/workspace/plain":          `"/workspace/plain"`,
		"/workspace/with space.txt": `"/workspace/with space.txt"`,
		`/workspace/quo"te`:         `"/workspace/quo\"te"`,
		"/workspace/it's":           `"/workspace/it's"`,
		"/workspace/hash#tag":       `"/workspace/hash#tag"`,
		"/workspace/ünï":            `"/workspace/ünï"`,
		"/workspace/dash -x":        `"/workspace/dash -x"`,
	}
	for in, want := range cases {
		got, err := Quote(in)
		if err != nil || got != want {
			t.Fatalf("Quote(%q) = %q, %v; want %q", in, got, err, want)
		}
		back, ok := Unquote(got)
		if !ok || back != in {
			t.Fatalf("Unquote(%q) = %q %v", got, back, ok)
		}
	}
	for _, bad := range []string{"a*b", "a?b", "a[b", "a{b", "a}b", `a\b`, "a\nb", "a\x00b", "a\x7fb"} {
		if _, err := Quote(bad); err == nil {
			t.Fatalf("Quote(%q) accepted", bad)
		}
	}
	if _, ok := Unquote(`"unterminated`); ok {
		t.Fatal("unterminated quote accepted")
	}
}

func TestScriptRendersTheBatchGrammar(t *testing.T) {
	var s Script
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Ls("/workspace/api"))
	must(s.Mkdir("/workspace/api"))
	must(s.Put("/home/op/my file.env", `/workspace/api/.env "prod"`))
	must(s.Chmod(0o600, `/workspace/api/.env "prod"`))
	must(s.Get("/workspace/build", "/home/op/out/.smith-get-1/build", true))
	must(s.Get("/workspace/report.html", "/home/op/out/.smith-get-1/report.html", false))
	want := strings.Join([]string{
		`-ls -lan "/workspace/api"`,
		`-mkdir "/workspace/api"`,
		`put "/home/op/my file.env" "/workspace/api/.env \"prod\""`,
		`chmod 600 "/workspace/api/.env \"prod\""`,
		`get -R "/workspace/build" "/home/op/out/.smith-get-1/build"`,
		`get "/workspace/report.html" "/home/op/out/.smith-get-1/report.html"`,
	}, "\n") + "\n"
	if s.String() != want {
		t.Fatalf("script =\n%s\nwant\n%s", s.String(), want)
	}
	if s.Len() != 6 {
		t.Fatalf("Len = %d", s.Len())
	}
	if (&Script{}).String() != "" {
		t.Fatal("empty script must render empty")
	}
	if err := s.Put("/home/op/glob*", "/workspace/x"); err == nil {
		t.Fatal("glob character must be refused")
	}
	// Every line has exactly one command; no line ever starts with a
	// user-controlled character.
	for _, line := range strings.Split(strings.TrimSpace(s.String()), "\n") {
		known := strings.HasPrefix(line, "-") || strings.HasPrefix(line, "put ") || strings.HasPrefix(line, "get ") || strings.HasPrefix(line, "chmod ")
		if strings.ContainsAny(line, "\r\x00") || !known {
			t.Fatalf("unexpected line %q", line)
		}
	}
}

func TestArgvUsesTheManagedConfigAndStdinBatch(t *testing.T) {
	got := strings.Join(Argv("/usr/bin/sftp", "/home/op/.ssh/smith.conf", "smith-demo"), " ")
	if got != "/usr/bin/sftp -F /home/op/.ssh/smith.conf -b - -- smith-demo" {
		t.Fatalf("argv = %q", got)
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]os.FileMode{"0600": 0o600, "600": 0o600, "755": 0o755, "0o640": 0o640, "0": 0} {
		got, err := ParseMode(in)
		if err != nil || got != want {
			t.Fatalf("ParseMode(%q) = %o, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "abc", "4755", "1777", "0800", "-1", "0x600"} {
		if _, err := ParseMode(bad); err == nil {
			t.Fatalf("ParseMode(%q) accepted", bad)
		}
	}
}

// listingFixture is what sftp -b prints for three ls commands in the C
// locale: an existing directory, one that does not exist (its error goes to
// stderr) and a directory with a quoted name.
const listingFixture = `sftp> -ls -lan "/workspace"
drwxr-xr-x    ? 1000     1000          200 Sep  9 12:27 /workspace/.
drwxr-xr-x    ? 0        0              80 Sep  9 12:27 /workspace/..
drwxr-xr-x    ? 1000     1000           40 Sep  9 12:27 /workspace/dir with space
prw-r--r--    ? 1000     1000            0 Sep  9 12:27 /workspace/fifo
-rw-r--r--    ? 1000     1000            6 Sep  9 12:27 /workspace/file with space.txt
lrwxrwxrwx    ? 1000     1000           11 Sep  9 12:27 /workspace/link
-rw-------    ? 1000     1000            0 Jan  1  2024 /workspace/old.txt
-rw-r--r--    ? 1000     1000            2 Sep  9 12:27 /workspace/quo"te.txt
-rw-r--r--    ? 1000     1000      3000000 Sep  9 12:27 /workspace/\303\274n\303\257.txt
sftp> -ls -lan "/workspace/nope"
sftp> -ls -lan "/workspace/quo\"te dir"
drwx------    ? 1000     1000           40 Sep  9 12:27 /workspace/quo"te dir/.
drwxr-xr-x    ? 1000     1000          200 Sep  9 12:27 /workspace/quo"te dir/..
-rw-------    ? 1000     1000           12 Sep  9 12:27 /workspace/quo"te dir/inner.txt
sftp> chmod 600 "/workspace/x"
this line belongs to no listing
`

func TestParseListingsReadsKindsSizesAndNames(t *testing.T) {
	got := ParseListings(listingFixture)
	ws, ok := got["/workspace"]
	if !ok || !ws.Exists() {
		t.Fatalf("no /workspace listing: %+v", got)
	}
	if len(ws.Entries) != 7 {
		t.Fatalf("entries = %+v", ws.Entries)
	}
	check := func(name string, kind Kind, size int64) {
		t.Helper()
		e, ok := ws.Lookup(name)
		if !ok || e.Kind != kind || e.Size != size {
			t.Fatalf("%q = %+v %v, want %s %d", name, e, ok, kind, size)
		}
	}
	check("dir with space", KindDir, 40)
	check("fifo", KindOther, 0)
	check("file with space.txt", KindFile, 6)
	check("link", KindSymlink, 11)
	check("old.txt", KindFile, 0)
	check(`quo"te.txt`, KindFile, 2)
	check("ünï.txt", KindFile, 3000000)
	if _, ok := ws.Lookup("."); ok {
		t.Fatal("dot entry must not be kept")
	}
	nope, ok := got["/workspace/nope"]
	if !ok || nope.Exists() {
		t.Fatalf("missing directory must parse as absent: %+v %v", nope, ok)
	}
	qd, ok := got[`/workspace/quo"te dir`]
	if !ok || !qd.Exists() {
		t.Fatalf("quoted directory listing missing: %+v", got)
	}
	if e, ok := qd.Lookup("inner.txt"); !ok || e.Size != 12 || e.Kind != KindFile {
		t.Fatalf("inner = %+v %v", e, ok)
	}
	if len(got) != 3 {
		t.Fatalf("listings = %d", len(got))
	}
	if ParseListings("")["/workspace"].Exists() {
		t.Fatal("empty output must not invent a listing")
	}
}

func TestDecodeOctalKeepsStrayBackslashes(t *testing.T) {
	if got := decodeOctal(`\303\274`); got != "ü" {
		t.Fatalf("decodeOctal = %q", got)
	}
	if got := decodeOctal(`a\b\12`); got != `a\b\12` {
		t.Fatalf("decodeOctal = %q", got)
	}
	if got := decodeOctal(`\101\1`); got != `A\1` {
		t.Fatalf("decodeOctal = %q", got)
	}
}

func writeFile(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestWalkSourceSkipsLinksAndOrdersEntries(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "b", "two.txt"), "22", 0o644)
	writeFile(t, filepath.Join(root, "a", "one.txt"), "1", 0o644)
	writeFile(t, filepath.Join(root, "a", "deep", "three.txt"), "333", 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "a", "leak")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(root, "b", "up")); err != nil {
		t.Fatal(err)
	}
	tree, err := WalkSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tree.Dirs, ",") != "a,a/deep,b" {
		t.Fatalf("dirs = %v", tree.Dirs)
	}
	var rels []string
	var total int64
	for _, f := range tree.Files {
		rels = append(rels, f.Rel)
		total += f.Size
	}
	if strings.Join(rels, ",") != "a/deep/three.txt,a/one.txt,b/two.txt" || total != 6 {
		t.Fatalf("files = %v total=%d", rels, total)
	}
	if len(tree.Skipped) != 2 {
		t.Fatalf("skipped = %v", tree.Skipped)
	}
	if _, err := WalkSource(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing source must fail")
	}
	// A name the batch grammar cannot carry stops the walk before any
	// connection would be made.
	writeFile(t, filepath.Join(root, "b", "glob*.txt"), "x", 0o644)
	if _, err := WalkSource(root); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("glob name must be invalid input, got %v", err)
	}
}

func TestSHA256FileMatchesTheStandardLibrary(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	writeFile(t, p, "hello sandbox\n", 0o600)
	sum, n, err := SHA256File(p)
	if err != nil || n != 14 {
		t.Fatalf("SHA256File = %q %d %v", sum, n, err)
	}
	want := sha256.Sum256([]byte("hello sandbox\n"))
	if sum != hex.EncodeToString(want[:]) {
		t.Fatalf("sum = %s", sum)
	}
	if _, _, err := SHA256File(p + ".missing"); err == nil {
		t.Fatal("missing file must fail")
	}
}

func TestSanitizeRemovesLinksSetsModesAndEnforcesTheCap(t *testing.T) {
	out := t.TempDir()
	root := filepath.Join(out, "tree")
	writeFile(t, filepath.Join(root, "a", "f1.txt"), "1234", 0o755)
	writeFile(t, filepath.Join(root, "f2.txt"), "56", 0o644)
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "a", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("f1.txt", filepath.Join(root, "a", "inside")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "a"), 0o777); err != nil {
		t.Fatal(err)
	}
	res, err := Sanitize(root, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != 2 || res.Total != 6 || len(res.Files) != 2 {
		t.Fatalf("sanitized = %+v", res)
	}
	for _, p := range []string{filepath.Join(root, "a", "escape"), filepath.Join(root, "a", "inside")} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s must be removed", p)
		}
	}
	for _, f := range res.Files {
		info, err := os.Stat(f.Path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %v %v", f.Path, info.Mode(), err)
		}
		if f.SHA256 == "" || f.Rel == "" {
			t.Fatalf("file record incomplete: %+v", f)
		}
	}
	for _, d := range []string{root, filepath.Join(root, "a")} {
		info, _ := os.Stat(d)
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode = %v", d, info.Mode())
		}
	}
	// The cap is checked over the total.
	if _, err := Sanitize(root, 5); ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "--max-bytes") {
		t.Fatalf("cap must be enforced, got %v", err)
	}
	// A single downloaded file is handled too, and a lone link is removed.
	single := filepath.Join(out, "single.txt")
	writeFile(t, single, "abc", 0o644)
	res, err = Sanitize(single, 0)
	if err != nil || len(res.Files) != 1 || res.Files[0].Rel != "" || res.Total != 3 {
		t.Fatalf("single = %+v %v", res, err)
	}
	if info, _ := os.Stat(single); info.Mode().Perm() != 0o600 {
		t.Fatalf("single mode = %v", info.Mode())
	}
	lone := filepath.Join(out, "lone")
	if err := os.Symlink("/etc/passwd", lone); err != nil {
		t.Fatal(err)
	}
	res, err = Sanitize(lone, 0)
	if err != nil || len(res.Removed) != 1 || len(res.Files) != 0 {
		t.Fatalf("lone link = %+v %v", res, err)
	}
	if _, err := os.Lstat(lone); !os.IsNotExist(err) {
		t.Fatal("lone link must be removed")
	}
}

func TestDirSizeCountsRegularFilesOnly(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a", "f1"), "1234", 0o600)
	writeFile(t, filepath.Join(root, "f2"), "56", 0o600)
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "l")); err != nil {
		t.Fatal(err)
	}
	if n, err := DirSize(root); err != nil || n != 6 {
		t.Fatalf("DirSize = %d %v", n, err)
	}
	if n, err := DirSize(filepath.Join(root, "gone")); err != nil || n != 0 {
		t.Fatalf("DirSize(missing) = %d %v", n, err)
	}
}

func TestMoveRefusesOverwritesWithoutForceAndNeverFollowsLinks(t *testing.T) {
	out := t.TempDir()
	staging := filepath.Join(out, ".smith-get-x")
	writeFile(t, filepath.Join(staging, "report.html"), "new", 0o600)
	final := filepath.Join(out, "report.html")
	// Fresh target: a plain rename.
	moved, err := Move(filepath.Join(staging, "report.html"), final, false)
	if err != nil || len(moved) != 1 || moved[0] != final {
		t.Fatalf("Move = %v %v", moved, err)
	}
	if data, _ := os.ReadFile(final); string(data) != "new" {
		t.Fatalf("content = %q", data)
	}
	// Existing target without force is a conflict; with force it is replaced.
	writeFile(t, filepath.Join(staging, "report.html"), "newer", 0o600)
	if _, err := Move(filepath.Join(staging, "report.html"), final, false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("overwrite without force = %v", err)
	}
	if _, err := Move(filepath.Join(staging, "report.html"), final, true); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(final); string(data) != "newer" {
		t.Fatalf("content after force = %q", data)
	}
	// A symlink at the target is refused even with force, and its target is
	// left alone.
	victim := filepath.Join(out, "victim")
	writeFile(t, victim, "keep", 0o600)
	link := filepath.Join(out, "link.html")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(staging, "link.html"), "evil", 0o600)
	if _, err := Move(filepath.Join(staging, "link.html"), link, true); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("link target must be refused, got %v", err)
	}
	if data, _ := os.ReadFile(victim); string(data) != "keep" {
		t.Fatalf("victim changed: %q", data)
	}
	// Directory into directory merges only with force; a link inside the
	// existing tree is refused; a type mismatch is refused.
	writeFile(t, filepath.Join(staging, "tree", "a", "f1"), "1", 0o600)
	writeFile(t, filepath.Join(staging, "tree", "f2"), "2", 0o600)
	dest := filepath.Join(out, "tree")
	writeFile(t, filepath.Join(dest, "f2"), "old", 0o600)
	writeFile(t, filepath.Join(dest, "existing"), "x", 0o600)
	if _, err := Move(filepath.Join(staging, "tree"), dest, false); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("merge without force = %v", err)
	}
	moved, err = Move(filepath.Join(staging, "tree"), dest, true)
	if err != nil || len(moved) != 2 {
		t.Fatalf("merge = %v %v", moved, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dest, "f2")); string(data) != "2" {
		t.Fatalf("merged f2 = %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(dest, "a", "f1")); string(data) != "1" {
		t.Fatalf("merged f1 = %q", data)
	}
	if _, err := os.Stat(filepath.Join(dest, "existing")); err != nil {
		t.Fatal("unrelated file must survive a merge")
	}
	writeFile(t, filepath.Join(staging, "tree2", "f"), "f", 0o600)
	writeFile(t, filepath.Join(out, "tree2"), "iamafile", 0o600)
	if _, err := Move(filepath.Join(staging, "tree2"), filepath.Join(out, "tree2"), true); err == nil || !strings.Contains(err.Error(), "different type") {
		t.Fatalf("type mismatch = %v", err)
	}
}

func TestEnsureOutDirAndStaging(t *testing.T) {
	base := t.TempDir()
	// Only the leaf is created (review finding E-I8): a missing parent is
	// the operator's to make, so that no shared directory turns private.
	if _, err := EnsureOutDir(filepath.Join(base, "new", "out")); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "parent of --out") {
		t.Fatalf("missing parent = %v", err)
	}
	out, err := EnsureOutDir(filepath.Join(base, "out"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("out = %v %v", info, err)
	}
	file := filepath.Join(base, "file")
	writeFile(t, file, "x", 0o600)
	if _, err := EnsureOutDir(file); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("file as --out = %v", err)
	}
	staging, err := StagingDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(staging) != out || !strings.HasPrefix(filepath.Base(staging), ".smith-get-") {
		t.Fatalf("staging = %s", staging)
	}
	if info, _ := os.Stat(staging); info.Mode().Perm() != 0o700 {
		t.Fatalf("staging mode = %v", info.Mode())
	}
	if LocalName("/home/op/dir/") != "dir" || LocalName("/home/op/.env") != ".env" {
		t.Fatal("LocalName must be the base name")
	}
}
