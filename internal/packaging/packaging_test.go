package packaging

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func testRoot(t *testing.T) string {
	t.Helper()
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestCommittedRecipesMatchRender keeps packaging/nfpm/ equal to what this
// package renders, the same way TestPackagingCopiesMatchEmbeddedTemplates
// keeps the unit copies. SMITH_UPDATE_NFPM=1 rewrites the files.
func TestCommittedRecipesMatchRender(t *testing.T) {
	root := testRoot(t)
	files, err := Render(root, PackageLayout())
	if err != nil {
		t.Fatal(err)
	}
	update := os.Getenv("SMITH_UPDATE_NFPM") == "1"
	for name, want := range files {
		target := filepath.Join(root, filepath.FromSlash(name))
		if update {
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("generated file missing: %v (run task nfpm-recipes)", err)
		}
		if string(got) != want {
			t.Errorf("%s differs from the render (run task nfpm-recipes)", name)
		}
	}
	// Every YAML under packaging/nfpm is generated; a hand-written one would
	// escape the checks below.
	matches, err := filepath.Glob(filepath.Join(root, "packaging", "nfpm", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range matches {
		rel, _ := filepath.Rel(root, m)
		if _, ok := files[filepath.ToSlash(rel)]; !ok {
			t.Errorf("%s is not produced by the generator", rel)
		}
	}
}

// The subset of nfpm's configuration the tests read back. Unknown fields are
// an error, so a misspelled key cannot hide here.
type recipeDoc struct {
	Name          string       `yaml:"name"`
	Arch          string       `yaml:"arch"`
	Platform      string       `yaml:"platform"`
	Version       string       `yaml:"version"`
	Release       string       `yaml:"release"`
	VersionSchema string       `yaml:"version_schema"`
	Section       string       `yaml:"section"`
	Priority      string       `yaml:"priority"`
	Maintainer    string       `yaml:"maintainer"`
	Vendor        string       `yaml:"vendor"`
	Homepage      string       `yaml:"homepage"`
	License       string       `yaml:"license"`
	Description   string       `yaml:"description"`
	Contents      []contentDoc `yaml:"contents"`
	Scripts       struct {
		PostInstall string `yaml:"postinstall"`
		PreRemove   string `yaml:"preremove"`
		PostRemove  string `yaml:"postremove"`
	} `yaml:"scripts"`
	Archlinux struct {
		Packager string `yaml:"packager"`
		Scripts  struct {
			PostUpgrade string `yaml:"postupgrade"`
		} `yaml:"scripts"`
	} `yaml:"archlinux"`
	RPM struct {
		Compression string            `yaml:"compression"`
		BuildHost   string            `yaml:"buildhost"`
		Signature   map[string]string `yaml:"signature"`
	} `yaml:"rpm"`
	Deb struct {
		Compression string            `yaml:"compression"`
		Signature   map[string]string `yaml:"signature"`
	} `yaml:"deb"`
	Overrides map[string]struct {
		Depends    []string `yaml:"depends"`
		Recommends []string `yaml:"recommends"`
	} `yaml:"overrides"`
}

type contentDoc struct {
	Src      string `yaml:"src"`
	Dst      string `yaml:"dst"`
	Type     string `yaml:"type"`
	Packager string `yaml:"packager"`
	FileInfo struct {
		Mode  int    `yaml:"mode"`
		Owner string `yaml:"owner"`
		Group string `yaml:"group"`
	} `yaml:"file_info"`
}

func loadRecipe(t *testing.T, root, file string) recipeDoc {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	var doc recipeDoc
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return doc
}

// TestRecipeContentsAreSafe reads the committed recipes back and checks what
// ADR-0017 D1 and D2 demand of every path: absolute and clean, nothing under
// /etc or /usr/local (host state is setup's), root-owned, 0755 for programs
// and directories and 0644 for everything else, and every source either a
// file of the tree or an output a Taskfile.yml task produces.
func TestRecipeContentsAreSafe(t *testing.T) {
	root := testRoot(t)
	for _, r := range Recipes() {
		doc := loadRecipe(t, root, r.File)
		if doc.Name != r.Package.Name || doc.Arch != "amd64" || doc.Platform != "linux" {
			t.Errorf("%s: name/arch/platform = %q/%q/%q", r.File, doc.Name, doc.Arch, doc.Platform)
		}
		if doc.Version != VersionVar || doc.Release != ReleaseVar || doc.VersionSchema != "none" {
			t.Errorf("%s: version fields %q %q %q must be the placeholders with version_schema none", r.File, doc.Version, doc.Release, doc.VersionSchema)
		}
		if doc.Section != "admin" || doc.Priority != "optional" || doc.Maintainer != Maintainer || doc.Homepage != Homepage || doc.License != License || doc.Description != r.Package.Description {
			t.Errorf("%s: metadata differs from the package data", r.File)
		}
		if doc.RPM.Signature["key_file"] != GPGKeyFileVar || doc.Deb.Signature["key_file"] != GPGKeyFileVar || doc.Deb.Signature["method"] != "debsign" {
			t.Errorf("%s: signature key files must come from %s (D6)", r.File, GPGKeyFileVar)
		}
		if doc.RPM.BuildHost != RPMBuildHost {
			t.Errorf("%s: rpm buildhost %q must be the fixed %q for reproducibility", r.File, doc.RPM.BuildHost, RPMBuildHost)
		}
		seen := map[string]bool{}
		for _, c := range doc.Contents {
			key := c.Dst + "|" + c.Packager
			if seen[key] || (c.Packager != "" && seen[c.Dst+"|"]) || (c.Packager == "" && (seen[c.Dst+"|deb"] || seen[c.Dst+"|rpm"] || seen[c.Dst+"|archlinux"])) {
				t.Errorf("%s: %s listed twice for the same format", r.File, c.Dst)
			}
			seen[key] = true
			if !path.IsAbs(c.Dst) || path.Clean(c.Dst) != c.Dst {
				t.Errorf("%s: dst %q is not an absolute clean path", r.File, c.Dst)
			}
			for _, forbidden := range []string{"/etc", "/usr/local", "/var", "/opt", "/home", "/run"} {
				if c.Dst == forbidden || strings.HasPrefix(c.Dst, forbidden+"/") {
					t.Errorf("%s: %s is under %s, which belongs to the host, not the package", r.File, c.Dst, forbidden)
				}
			}
			if c.FileInfo.Owner != "root" || c.FileInfo.Group != "root" {
				t.Errorf("%s: %s is not root:root", r.File, c.Dst)
			}
			if c.Packager != "" && c.Packager != "deb" && c.Packager != "rpm" && c.Packager != "archlinux" {
				t.Errorf("%s: %s has unknown packager %q", r.File, c.Dst, c.Packager)
			}
			program := strings.HasPrefix(c.Dst, "/usr/bin/") || strings.HasPrefix(c.Dst, "/usr/lib/smith/")
			switch {
			case c.Type == "dir":
				if c.Src != "" || c.FileInfo.Mode != 0o755 {
					t.Errorf("%s: directory %s must have no src and mode 0755", r.File, c.Dst)
				}
			case c.Type != "":
				t.Errorf("%s: %s has type %q; only files and dir are used", r.File, c.Dst, c.Type)
			case program && c.FileInfo.Mode != 0o755, !program && c.FileInfo.Mode != 0o644:
				t.Errorf("%s: %s has mode %04o", r.File, c.Dst, c.FileInfo.Mode)
			case c.Src == "" || path.IsAbs(c.Src) || path.Clean(c.Src) != c.Src:
				t.Errorf("%s: %s has src %q, want a clean repository-relative path", r.File, c.Dst, c.Src)
			default:
				checkSource(t, root, r.File, c.Src)
			}
		}
	}
}

// checkSource requires a repository file to exist, and a build output only
// when its Taskfile.yml task has run (its dist/ directory exists), so the test
// passes on a fresh checkout and catches a stale recipe after `task packages`.
func checkSource(t *testing.T, root, file, src string) {
	t.Helper()
	if !strings.HasPrefix(src, "dist/") {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(src))); err != nil {
			t.Errorf("%s: src %s is not in the repository: %v", file, src, err)
		}
		return
	}
	gate := filepath.Join(root, filepath.FromSlash(path.Dir(src)))
	switch src {
	case ThirdPartyLicenses:
		gate = filepath.Join(root, "dist", "packages")
	case ThirdPartyLicensesDesktop:
		// The desktop packages have their own output directory, so that
		// building them alone does not look like a `task packages` run.
		gate = filepath.Join(root, "dist", "packages-desktop")
	}
	if _, err := os.Stat(gate); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(src))); err != nil {
		t.Errorf("%s: build output %s is missing although %s exists: %v", file, src, gate, err)
	}
}

// TestDependencyTables pins the dependency lists of every recipe and format to
// the ADR-0017 D9/D10 table, written out here independently of the data in
// packaging.go.
func TestDependencyTables(t *testing.T) {
	root := testRoot(t)
	type deps struct{ depends, recommends []string }
	// The VM backend's packages are weak dependencies on every target
	// (ADR-0037 D1): a host with backends.qemu.enabled false needs none.
	arch := deps{
		depends:    []string{"smith=${SMITH_VERSION}-${SMITH_RELEASE}", "docker", "rootlesskit", "slirp4netns", "passt", "fuse-overlayfs", "shadow", "openssh", "nftables"},
		recommends: []string{"qemu-base", "qemu-img", "virtiofsd", "cdrtools"},
	}
	deb := deps{
		depends:    []string{"smith (= ${SMITH_VERSION}-${SMITH_RELEASE})", "uidmap", "dbus-user-session", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"},
		recommends: []string{"docker-ce", "docker-ce-rootless-extras", "qemu-system-x86", "qemu-utils", "virtiofsd", "genisoimage"},
	}
	fedora := deps{
		depends:    []string{"smith = ${SMITH_VERSION}", "shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "moby-engine", "moby-engine-rootless-extras"},
		recommends: []string{"qemu-kvm-core", "qemu-img", "virtiofsd", "genisoimage"},
	}
	suse := deps{
		depends:    []string{"smith = ${SMITH_VERSION}", "shadow", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables", "docker", "docker-rootless-extras"},
		recommends: []string{"qemu-x86", "qemu-tools", "virtiofsd", "xorriso"},
	}
	el := deps{
		depends:    []string{"smith = ${SMITH_VERSION}", "shadow-utils", "slirp4netns", "passt", "fuse-overlayfs", "openssh-server", "nftables"},
		recommends: []string{"docker-ce", "docker-ce-rootless-extras", "qemu-kvm", "qemu-img", "virtiofsd", "genisoimage"},
	}
	want := map[string]map[string]deps{
		"packaging/nfpm/smith.yaml":           {"archlinux": {}, "deb": {}, "rpm": {}},
		"packaging/nfpm/smith-host.yaml":      {"archlinux": arch, "deb": deb, "rpm": fedora},
		"packaging/nfpm/smith-host.suse.yaml": {"archlinux": arch, "deb": deb, "rpm": suse},
		"packaging/nfpm/smith-host.el.yaml":   {"archlinux": arch, "deb": deb, "rpm": el},
		// smith-desktop: the packages that own the libraries its binary
		// links (libgtk-4.so.1, libwebkitgtk-6.0.so.4 and, with the latter,
		// libjavascriptcoregtk-6.0.so.1), per format and nothing else.
		"packaging/nfpm/smith-desktop.yaml": {
			"archlinux": {depends: []string{"gtk4", "webkitgtk-6.0"}},
			"deb":       {depends: []string{"libgtk-4-1", "libwebkitgtk-6.0-4"}},
			"rpm":       {depends: []string{"gtk4", "webkitgtk6.0"}},
		},
	}
	for file, formats := range want {
		doc := loadRecipe(t, root, file)
		if len(doc.Overrides) != 3 {
			t.Errorf("%s: %d overrides, want deb, rpm and archlinux", file, len(doc.Overrides))
		}
		for format, d := range formats {
			got := doc.Overrides[format]
			if strings.Join(got.Depends, ",") != strings.Join(d.depends, ",") {
				t.Errorf("%s %s depends = %v, want %v", file, format, got.Depends, d.depends)
			}
			if strings.Join(got.Recommends, ",") != strings.Join(d.recommends, ",") {
				t.Errorf("%s %s recommends = %v, want %v", file, format, got.Recommends, d.recommends)
			}
			for _, dep := range append(got.Depends, got.Recommends...) {
				if format == "deb" && strings.HasPrefix(dep, "rootlesskit") {
					t.Errorf("%s: deb must never depend on rootlesskit (review 5.2, finding 4)", file)
				}
				if format != "deb" && strings.HasPrefix(dep, "docker-ce") && file != "packaging/nfpm/smith-host.el.yaml" {
					t.Errorf("%s %s: docker-ce is Docker's repository package; only deb and el name it (D10)", file, format)
				}
			}
		}
	}
}

// TestHostRecipeShipsWhatD1AndD5Say checks the smith-host contents against the
// ADR: static units under /usr/lib/systemd/system, the images tree with the
// lock inside it under /usr/share/smith/images, prebuilt image helpers under
// /usr/lib/smith/image, no spikes, no .gitignore, nothing from a context
// drop zone except its README.
func TestHostRecipeShipsWhatD1AndD5Say(t *testing.T) {
	root := testRoot(t)
	doc := loadRecipe(t, root, "packaging/nfpm/smith-host.yaml")
	dsts := map[string]contentDoc{}
	for _, c := range doc.Contents {
		dsts[c.Dst] = c
	}
	for _, want := range []string{
		"/usr/bin/smithd", "/usr/bin/smith-egress", "/usr/bin/smith-imagebuild",
		"/usr/lib/smith/smith-ingress", "/usr/lib/smith/smith-authorized-keys", "/usr/lib/smith/smith-control-stdio",
		"/usr/lib/systemd/system/smithd.service", "/usr/lib/systemd/system/smith-egress.service", "/usr/lib/systemd/system/smith-nft.service",
		"/usr/lib/smith/image/smith-session-init", "/usr/lib/smith/image/smith-connect", "/usr/lib/smith/image/smith-fake-agent", "/usr/lib/smith/image/smith-git-credential",
		"/usr/share/smith/images/versions.lock.yaml", "/usr/share/smith/images/interactive/Dockerfile", "/usr/share/smith/images/headless/Dockerfile",
		"/usr/share/smith/images/headless/context/README.md", "/usr/share/smith/images/interactive/context/bin",
		"/usr/share/doc/smith-host/ARCHITECTURE.md", "/usr/share/doc/smith-host/runbooks/quickstart.md", "/usr/share/doc/smith-host/THIRD_PARTY_LICENSES",
		"/usr/lib/smith", "/usr/lib/smith/image", "/usr/share/smith", "/usr/share/smith/images",
	} {
		if _, ok := dsts[want]; !ok {
			t.Errorf("smith-host does not ship %s", want)
		}
	}
	if c := dsts["/usr/share/smith/images/interactive/context/bin"]; c.Type != "dir" {
		t.Errorf("interactive/context/bin must be an empty directory entry, got type %q src %q", c.Type, c.Src)
	}
	for dst, c := range dsts {
		switch {
		case strings.Contains(dst, "/spikes/"):
			t.Errorf("spike shipped: %s", dst)
		case strings.HasSuffix(dst, "/.gitignore"):
			t.Errorf(".gitignore shipped: %s", dst)
		case strings.Contains(dst, "/context/") && c.Type != "dir" && !strings.HasSuffix(dst, "/context/README.md"):
			t.Errorf("build-time drop zone content shipped: %s", dst)
		case dst == "/usr/bin/smith" || strings.HasPrefix(dst, "/usr/share/doc/smith/"):
			t.Errorf("client file in smith-host: %s", dst)
		}
	}
	smith := loadRecipe(t, root, "packaging/nfpm/smith.yaml")
	for _, c := range smith.Contents {
		if strings.HasPrefix(c.Dst, "/usr/lib/") || strings.HasPrefix(c.Dst, "/usr/share/smith") || (strings.HasPrefix(c.Dst, "/usr/bin/") && c.Dst != "/usr/bin/smith") {
			t.Errorf("host file in smith: %s", c.Dst)
		}
	}
	for _, want := range []string{"/usr/bin/smith", "/usr/share/bash-completion/completions/smith", "/usr/share/zsh/site-functions/_smith", "/usr/share/fish/vendor_completions.d/smith.fish", "/usr/share/doc/smith/copyright", "/usr/share/doc/smith/THIRD_PARTY_LICENSES", "/usr/share/licenses/smith/LICENSE"} {
		found := false
		for _, c := range smith.Contents {
			found = found || c.Dst == want
		}
		if !found {
			t.Errorf("smith does not ship %s", want)
		}
	}
}

// TestMaintainerScripts: only smith-host has them, and they do nothing but a
// daemon-reload guarded by a running systemd.
func TestMaintainerScripts(t *testing.T) {
	root := testRoot(t)
	smith := loadRecipe(t, root, "packaging/nfpm/smith.yaml")
	if smith.Scripts.PostInstall != "" || smith.Scripts.PreRemove != "" || smith.Scripts.PostRemove != "" || smith.Archlinux.Scripts.PostUpgrade != "" {
		t.Error("the smith package must have no maintainer scripts")
	}
	for _, file := range []string{"packaging/nfpm/smith-host.yaml", "packaging/nfpm/smith-host.suse.yaml", "packaging/nfpm/smith-host.el.yaml"} {
		doc := loadRecipe(t, root, file)
		if doc.Scripts.PostInstall != ScriptPostInstall || doc.Scripts.PreRemove != ScriptPreRemove || doc.Scripts.PostRemove != ScriptPostRemove || doc.Archlinux.Scripts.PostUpgrade != ScriptPostUpgrade {
			t.Errorf("%s: scripts = %+v / %q", file, doc.Scripts, doc.Archlinux.Scripts.PostUpgrade)
		}
	}
	forbidden := regexp.MustCompile(`systemctl\s+(enable|disable|start|stop|restart|reload|mask|preset)\b|\$\(<|read\b|\bcat\b|/etc/`)
	for _, script := range []string{ScriptPostInstall, ScriptPreRemove, ScriptPostRemove, ScriptPostUpgrade} {
		p := filepath.Join(root, filepath.FromSlash(script))
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("%s is not executable", script)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.HasPrefix(text, "#!/bin/sh\n") || !strings.Contains(text, "\nset -eu\n") {
			t.Errorf("%s must be a #!/bin/sh script with set -eu", script)
		}
		switch script {
		case ScriptPreRemove:
			// The pre-remove changes nothing: it refuses the removal while
			// smithd runs and names `smith uninstall`; an upgrade passes.
			if !strings.Contains(text, "[ -d /run/systemd/system ]") || !strings.Contains(text, "systemctl is-active --quiet smithd.service") ||
				!strings.Contains(text, "exit 1") || !strings.Contains(text, "smith uninstall") || !strings.Contains(text, "upgrade|[1-9]*) exit 0") {
				t.Errorf("%s must refuse the removal while smithd.service is active and pass on an upgrade", script)
			}
		default:
			if !strings.Contains(text, "[ -d /run/systemd/system ]") || !strings.Contains(text, "systemctl daemon-reload") {
				t.Errorf("%s must run systemctl daemon-reload only when systemd is running", script)
			}
		}
		var code []string
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") {
				code = append(code, line)
			}
		}
		if m := forbidden.FindString(strings.Join(code, "\n")); m != "" {
			t.Errorf("%s does more than a daemon-reload: %q", script, m)
		}
	}
}

// TestEveryCommandIsPackaged makes a new cmd/* a packaging decision: it must
// be in exactly one of the binary lists.
func TestEveryCommandIsPackaged(t *testing.T) {
	root := testRoot(t)
	entries, err := os.ReadDir(filepath.Join(root, "cmd"))
	if err != nil {
		t.Fatal(err)
	}
	var cmds []string
	for _, e := range entries {
		if e.IsDir() {
			cmds = append(cmds, e.Name())
		}
	}
	var packaged []string
	for _, list := range [][]string{ClientBinaries, HostBinaries, HostHelpers, ImageHelpers} {
		packaged = append(packaged, list...)
	}
	sort.Strings(cmds)
	sort.Strings(packaged)
	if strings.Join(cmds, " ") != strings.Join(packaged, " ") {
		t.Errorf("cmd/* = %v\npackaged = %v", cmds, packaged)
	}
}

// TestListsMatchTaskfile keeps the values Taskfile.yml owns (the package
// layout it injects with -ldflags, the image helper list, the dist/
// directories) equal to what the recipes assume.
func TestListsMatchTaskfile(t *testing.T) {
	root := testRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "Taskfile.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Vars  map[string]any `yaml:"vars"`
		Tasks map[string]struct {
			Deps []string `yaml:"deps"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(data, &tf); err != nil {
		t.Fatal(err)
	}
	value := func(name string) string {
		v, ok := tf.Vars[name].(string)
		if !ok {
			t.Fatalf("Taskfile.yml has no static variable %s", name)
		}
		return v
	}
	l := PackageLayout()
	for name, want := range map[string]string{"PKG_BINDIR": l.Bindir, "PKG_LIBEXEC": l.Libexecdir, "PKG_DATADIR": l.Datadir, "PKG_UNITDIR": l.Unitdir} {
		if got := value(name); got != want {
			t.Errorf("Taskfile.yml %s = %q, packaging layout %q", name, got, want)
		}
	}
	if got := value("IMAGE_HELPERS"); got != strings.Join(ImageHelpers, " ") {
		t.Errorf("Taskfile.yml IMAGE_HELPERS = %q, packaging.ImageHelpers %q", got, ImageHelpers)
	}
	if got := value("DIST"); got != "dist" {
		t.Errorf("Taskfile.yml DIST = %q, the recipes read dist/", got)
	}
	for _, want := range []string{DistPackage, DistUnits, DistImageBin, DistCompletions, ThirdPartyLicenses} {
		if !strings.Contains(string(data), strings.Replace(want, "dist", "{{.DIST}}", 1)) {
			t.Errorf("Taskfile.yml does not produce %s", want)
		}
	}
	for _, name := range []string{"package-build", "units", "image-helpers", "completions", "licenses", "nfpm-recipes"} {
		if _, ok := tf.Tasks[name]; !ok {
			t.Errorf("Taskfile.yml lacks task %q", name)
		}
	}
	want := []string{"package-build", "units", "image-helpers", "completions", "licenses"}
	if got := tf.Tasks["packages"].Deps; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("Taskfile.yml packages deps = %v, want %v", got, want)
	}
}

// TestImageFilesSelection pins the exclusion rules of the shipped images tree.
func TestImageFilesSelection(t *testing.T) {
	root := testRoot(t)
	files, err := ImageFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	rels := map[string]ImageFile{}
	for _, f := range files {
		rels[f.Rel] = f
		switch {
		case strings.HasPrefix(f.Rel, "spikes/"), f.Rel == "spikes":
			t.Errorf("spike selected: %s", f.Rel)
		case path.Base(f.Rel) == ".gitignore":
			t.Errorf(".gitignore selected: %s", f.Rel)
		case !f.Dir && inContext(f.Rel) && f.Rel != "headless/context/README.md":
			t.Errorf("drop zone content selected: %s", f.Rel)
		}
	}
	for _, want := range []string{"versions.lock.yaml", "interactive/Dockerfile", "headless/Dockerfile", "headless/context/README.md", "interactive/seed/home-dev/.zshrc"} {
		if _, ok := rels[want]; !ok {
			t.Errorf("not selected: %s", want)
		}
	}
	if d, ok := rels["interactive/context/bin"]; !ok || !d.Dir {
		t.Errorf("interactive/context/bin must be selected as an empty directory, got %+v", d)
	}
	if !sort.SliceIsSorted(files, func(i, j int) bool { return files[i].Rel < files[j].Rel }) {
		t.Error("selection is not sorted")
	}
}

// TestBuildsMatrix pins the eight artifacts of `task packages` and the rpm
// release suffixes that tell the variants apart.
func TestBuildsMatrix(t *testing.T) {
	var got []string
	for _, b := range Builds() {
		got = append(got, path.Base(b.Recipe)+" "+string(b.Format)+" "+b.Target+" "+b.ReleaseSuffix)
	}
	// The variant recipes could build deb and Arch too, but task packages
	// builds those once, from smith-host.yaml.
	want := []string{
		"smith.yaml archlinux arch ", "smith.yaml deb deb ", "smith.yaml rpm rpm ",
		"smith-host.yaml archlinux arch ", "smith-host.yaml deb deb ", "smith-host.yaml rpm fedora .fedora",
		"smith-host.suse.yaml rpm suse .suse",
		"smith-host.el.yaml rpm el .el",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("builds:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestDebianCopyright(t *testing.T) {
	for _, p := range []Package{PackageSmith, PackageSmithHost} {
		text := DebianCopyright(p)
		for _, want := range []string{
			"Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/\n",
			"Upstream-Name: smith\n", "Upstream-Contact: " + Maintainer + "\n", "Source: " + Homepage + "\n",
			"\nFiles: *\n", "License: Apache-2.0\n", "/usr/share/doc/" + p.Name + "/THIRD_PARTY_LICENSES", "/usr/share/doc/" + p.Name + "/LICENSE",
			"/usr/share/common-licenses/Apache-2.0",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s copyright lacks %q", p.Name, want)
			}
		}
	}
}

// TestDesktopEntryMatchesTheApplication holds the three places that name
// smith-desktop to the desktop to one id: the application itself, its
// desktop entry and its icon. A window whose id differs from its entry's
// is shown without the launcher's icon and is not grouped with it.
func TestDesktopEntryMatchesTheApplication(t *testing.T) {
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	main, err := os.ReadFile(filepath.Join(root, "desktop", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(main), `const applicationID = "`+DesktopAppID+`"`) {
		t.Errorf("desktop/main.go does not name the application %s", DesktopAppID)
	}
	entry, err := os.ReadFile(filepath.Join(root, DesktopEntry))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"[Desktop Entry]", "Type=Application", "Exec=" + PackageSmithDesktop.Name, "Icon=" + DesktopAppID, "StartupWMClass=" + DesktopAppID, "Terminal=false"} {
		if !strings.Contains("\n"+string(entry), "\n"+line+"\n") {
			t.Errorf("%s lacks the line %q", DesktopEntry, line)
		}
	}
	if _, err := os.Stat(filepath.Join(root, DesktopIcon)); err != nil {
		t.Error(err)
	}
}

// TestDesktopPackage pins what sets smith-desktop apart from the other
// two: it depends on the two libraries and on nothing of Smith, it is not
// among the builds of `task packages`, and no rpm is built where the
// library names were not verified.
func TestDesktopPackage(t *testing.T) {
	for _, b := range Builds() {
		if strings.Contains(b.Recipe, PackageSmithDesktop.Name) {
			t.Fatalf("task packages builds %s", b.Recipe)
		}
	}
	builds := DesktopBuilds()
	if len(builds) != 3 {
		t.Fatalf("desktop builds = %+v", builds)
	}
	for _, b := range builds {
		if b.Format == FormatRPM && b.Target != TargetFedora.Name {
			t.Errorf("an rpm for %s, whose library names are not verified", b.Target)
		}
	}
	if len(TargetSUSE.DesktopDepends)+len(TargetEL.DesktopDepends) != 0 {
		t.Error("openSUSE or EL got desktop dependencies; build an rpm for them only once the names are verified")
	}
	root, err := RepoRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	text, err := RenderRecipe(root, PackageLayout(), Recipes()[len(Recipes())-1])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: smith-desktop", "dst: /usr/bin/smith-desktop", "dst: /usr/share/applications/" + DesktopAppID + ".desktop",
		"dst: /usr/share/icons/hicolor/scalable/apps/" + DesktopAppID + ".svg", "- libwebkitgtk-6.0-4", "- webkitgtk-6.0", "- webkitgtk6.0", "- libgtk-4-1"} {
		if !strings.Contains(text, want) {
			t.Errorf("the recipe lacks %q", want)
		}
	}
	for _, not := range []string{"smith = ", "smith=", "docker", "scripts:", "/etc/", "dst: /usr/share/applications\n", "dst: /usr/share/icons" + "\n"} {
		if strings.Contains(text, not) {
			t.Errorf("the recipe contains %q", not)
		}
	}
}
