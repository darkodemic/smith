// Command nfpmgen is the build tool behind the native packages (ADR-0017 D3,
// D9). It lives under internal/ on purpose: Taskfile.yml builds every cmd/*
// into bin/ and into the packages, and this must ship in neither.
//
//	nfpmgen render   [-root DIR] [-check]        write packaging/nfpm/*.yaml and the Debian copyright files
//	nfpmgen version  -describe STR [-release]    print the version fields of every format as shell assignments
//	nfpmgen licenses [-root DIR] -out FILE       write the THIRD_PARTY_LICENSES document from the module cache
//	nfpmgen package  -describe STR -epoch N -out DIR [-nfpm PATH] [-release]
//	                                             run nfpm for every recipe and format into DIR
//	nfpmgen tarball  -describe STR -epoch N -out DIR [-release] [-pins]
//	                                             write the release tarball, SHA256SUMS and the release notes into DIR
//
// `task packages` runs render's output through package; the tests keep the
// committed recipes equal to render. `task release` runs tarball (ADR-0042).
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/packaging"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "nfpmgen: usage: nfpmgen render|version|licenses|package|tarball [flags]")
		return 2
	}
	var err error
	switch args[0] {
	case "render":
		err = render(args[1:], stdout)
	case "version":
		err = version(args[1:], stdout)
	case "licenses":
		err = licenses(args[1:], stdout)
	case "package":
		err = pkg(args[1:], stdout)
	case "tarball":
		err = tarball(args[1:], stdout)
	default:
		err = fmt.Errorf("unknown subcommand %q (render, version, licenses, package, tarball)", args[0])
	}
	if err != nil {
		if err == flag.ErrHelp {
			return 2
		}
		fmt.Fprintln(stderr, "nfpmgen:", err)
		return 1
	}
	return 0
}

func repoRoot(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	return packaging.RepoRoot(".")
}

// render writes the generated files, or with -check reports the ones that
// differ from the committed copies without writing.
func render(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("nfpmgen render", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root (default: found from the working directory)")
	check := fs.Bool("check", false, "compare with the committed files instead of writing; exit 1 on a difference")
	if err := fs.Parse(args); err != nil {
		return err
	}
	root, err := repoRoot(*rootFlag)
	if err != nil {
		return err
	}
	files, err := packaging.Render(root, packaging.PackageLayout())
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	stale := 0
	for _, name := range names {
		target := filepath.Join(root, filepath.FromSlash(name))
		if *check {
			got, err := os.ReadFile(target)
			if err != nil || string(got) != files[name] {
				fmt.Fprintf(stdout, "%s: differs from the render\n", name)
				stale++
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(files[name]), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(stdout, name)
	}
	if stale > 0 {
		return fmt.Errorf("%d generated file(s) differ; run `go run ./internal/packaging/nfpmgen render`", stale)
	}
	return nil
}

// parseVersion is shared by version and package: -describe is required, and
// -release refuses everything but a clean exact tag.
func parseVersion(describe string, release bool) (packaging.Version, error) {
	if describe == "" {
		return packaging.Version{}, fmt.Errorf("-describe is required (the output of `git describe --tags --always --dirty`)")
	}
	v, err := packaging.ParseDescribe(describe)
	if err != nil {
		return packaging.Version{}, err
	}
	if release && !v.IsRelease() {
		return packaging.Version{}, fmt.Errorf("-release given but %q is not a clean exact tag; a release is built from the tag itself", describe)
	}
	return v, nil
}

func version(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("nfpmgen version", flag.ContinueOnError)
	describe := fs.String("describe", "", "output of `git describe --tags --always --dirty`")
	release := fs.Bool("release", false, "refuse anything but a clean exact tag")
	if err := fs.Parse(args); err != nil {
		return err
	}
	v, err := parseVersion(*describe, *release)
	if err != nil {
		return err
	}
	for _, line := range v.Env() {
		fmt.Fprintln(stdout, line)
	}
	return nil
}

func licenses(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("nfpmgen licenses", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root (default: found from the working directory)")
	out := fs.String("out", "", "file to write (required)")
	goBin := fs.String("go", "go", "go command")
	desktop := fs.Bool("desktop", false, "the document of the smith-desktop package: the modules of the desktop module and the npm part named by -npm")
	npmFile := fs.String("npm", "", "with -desktop: file with the licenses of the frontend's npm packages (desktop/frontend/scripts/licenses.mjs writes it)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	root, err := repoRoot(*rootFlag)
	if err != nil {
		return err
	}
	var data []byte
	if *desktop {
		if *npmFile == "" {
			return fmt.Errorf("-desktop needs -npm")
		}
		npm, rerr := os.ReadFile(*npmFile)
		if rerr != nil {
			return rerr
		}
		data, err = packaging.CollectDesktopLicenses(root, *goBin, npm)
	} else {
		data, err = packaging.CollectLicenses(root, *goBin)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil { //nolint:gosec // G703: the path is the operator's own -out argument to a build tool
		return err
	}
	fmt.Fprintf(stdout, "%s (%d bytes)\n", *out, len(data))
	return nil
}

// pkg runs nfpm once per build of packaging.Builds with the version fields
// of that build in the environment, and writes SHA256SUMS over the results.
// nfpm resolves the recipe's src paths against the working directory, so it
// runs in the repository root.
func pkg(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("nfpmgen package", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root (default: found from the working directory)")
	describe := fs.String("describe", "", "output of `git describe --tags --always --dirty`")
	release := fs.Bool("release", false, "refuse anything but a clean exact tag")
	epoch := fs.String("epoch", "", "SOURCE_DATE_EPOCH for every timestamp in the packages (required)")
	out := fs.String("out", "", "directory for the artifacts (required)")
	nfpm := fs.String("nfpm", "nfpm", "nfpm command")
	desktop := fs.Bool("desktop", false, "build the smith-desktop packages instead of smith and smith-host")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || *epoch == "" {
		return fmt.Errorf("-out and -epoch are required")
	}
	v, err := parseVersion(*describe, *release)
	if err != nil {
		return err
	}
	root, err := repoRoot(*rootFlag)
	if err != nil {
		return err
	}
	outDir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	env := os.Environ()
	env = append(env, "SOURCE_DATE_EPOCH="+*epoch)
	builds := packaging.Builds()
	if *desktop {
		builds = packaging.DesktopBuilds()
	}
	for _, b := range builds {
		ver, rel := v.Fields(b.Format)
		rel += b.ReleaseSuffix
		fmt.Fprintf(stdout, "nfpm %s %s: %s version %s release %s\n", b.Recipe, b.Format, b.Target, ver, rel)
		cmd := exec.Command(*nfpm, "package", "-f", b.Recipe, "-p", string(b.Format), "-t", outDir+string(filepath.Separator))
		cmd.Dir = root
		cmd.Env = append(env, "SMITH_VERSION="+ver, "SMITH_RELEASE="+rel)
		cmd.Stdout = stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("nfpm %s %s: %w", b.Recipe, b.Format, err)
		}
	}
	return writeSums(outDir, stdout)
}

// writeSums writes SHA256SUMS over the package files in dir, in the format of
// sha256sum(1), so that `sha256sum -c SHA256SUMS` verifies them (ADR-0017 D4).
func writeSums(dir string, stdout io.Writer) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (!strings.HasSuffix(name, ".deb") && !strings.HasSuffix(name, ".rpm") && !strings.HasSuffix(name, ".pkg.tar.zst")) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%x  %s\n", sha256.Sum256(data), name)
	}
	sums := filepath.Join(dir, "SHA256SUMS")
	if err := os.WriteFile(sums, []byte(b.String()), 0o644); err != nil {
		return err
	}
	fmt.Fprint(stdout, b.String())
	return nil
}

// Files tarball writes into its output directory next to the tarball.
const (
	sumsFile  = "SHA256SUMS"
	notesFile = "RELEASE_NOTES.md"
)

// tarball writes the release tarball of ADR-0042 D2 from the outputs of
// `task build`, `task image-helpers` and `task licenses`, SHA256SUMS over
// it, and the release notes (the version's section of CHANGELOG.md).
//
// With -release it is the gate of a release (ADR-0042 D3, D4) and refuses,
// before it writes anything: a describe string that is not a clean exact
// release tag; a lock with an unresolved pin; an image helper whose SHA-256
// is not the one the lock pins; a changelog without a section for the
// version. Without -release the same checks are reported and the tarball is
// a development build, which a source build may make from any commit.
//
// -pins applies the two gates about the lock alone, on any commit. It is
// what the pull request that records the pins of a release is checked with,
// before a tag exists: a wrong pin is found there and not after the tag was
// pushed.
func tarball(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("nfpmgen tarball", flag.ContinueOnError)
	rootFlag := fs.String("root", "", "repository root (default: found from the working directory)")
	describe := fs.String("describe", "", "output of `git describe --tags --always --dirty`")
	release := fs.Bool("release", false, "apply the release gates: a clean exact tag, a fully pinned lock, helpers that match their pins, release notes")
	pins := fs.Bool("pins", false, "apply only the gates about the lock: fully pinned, and helpers that match their pins")
	epochFlag := fs.String("epoch", "", "SOURCE_DATE_EPOCH for every timestamp in the tarball (required)")
	out := fs.String("out", "", "directory for the tarball, SHA256SUMS and the release notes (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || *epochFlag == "" {
		return fmt.Errorf("-out and -epoch are required")
	}
	if *describe == "" {
		return fmt.Errorf("-describe is required (the output of `git describe --tags --always --dirty`)")
	}
	epoch, err := strconv.ParseInt(*epochFlag, 10, 64)
	if err != nil || epoch < 0 {
		return fmt.Errorf("-epoch %q is not a number of seconds since the Unix epoch", *epochFlag)
	}
	v, err := packaging.ParseReleaseDescribe(*describe)
	if err != nil {
		return err
	}
	if *release && !v.IsRelease() {
		return fmt.Errorf("-release given but %q is not a clean exact tag vX.Y.Z or vX.Y.Z-rc.N; a release is built from the tag itself", *describe)
	}
	root, err := repoRoot(*rootFlag)
	if err != nil {
		return err
	}

	if err := checkHelperPins(root, stdout); err != nil {
		if *release || *pins {
			return err
		}
		fmt.Fprintf(stdout, "development tarball: %v\n", err)
	}
	changelog, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md"))
	if err != nil {
		return err
	}
	notes, err := packaging.ReleaseNotes(string(changelog), v)
	if err != nil {
		if *release {
			return err
		}
		fmt.Fprintf(stdout, "development tarball: %v\n", err)
	}

	contents, err := packaging.TarballContents(root)
	if err != nil {
		return err
	}
	outDir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	name := v.TarballName()
	f, err := os.Create(filepath.Join(outDir, name))
	if err != nil {
		return err
	}
	if err := packaging.WriteTarball(f, root, v.TopDir(), contents, epoch); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		return err
	}
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)
	if err := os.WriteFile(filepath.Join(outDir, sumsFile), []byte(sums), 0o644); err != nil { //nolint:gosec // G703: the directory is the operator's own -out argument to a build tool
		return err
	}
	if notes != "" {
		if err := os.WriteFile(filepath.Join(outDir, notesFile), []byte(notes), 0o644); err != nil { //nolint:gosec // G703: as above, the operator's own -out argument
			return err
		}
	}
	fmt.Fprint(stdout, sums)
	return nil
}

// checkHelperPins prints the SHA-256 of every image helper the tarball will
// carry and reports a lock that does not pin exactly those bytes: an
// unresolved pin anywhere in the lock, or a helper that differs from its
// pin. It is the policy smith-imagebuild applies in the extracted tarball
// (images.CheckPins without --allow-unpinned-helpers), asked here before the
// tarball exists.
func checkHelperPins(root string, stdout io.Writer) error {
	bins := make(map[string]string, len(packaging.ImageHelpers))
	for _, h := range packaging.ImageHelpers {
		bins[h] = filepath.Join(root, filepath.FromSlash(packaging.DistImageBin), h)
	}
	pins, err := images.HelperPins(bins)
	if err != nil {
		return fmt.Errorf("%w (run task image-helpers first)", err)
	}
	for _, h := range packaging.ImageHelpers {
		fmt.Fprintf(stdout, "helper %s  %s\n", pins[h], h)
	}
	lock, err := imagelock.Load(filepath.Join(root, "images", "versions.lock.yaml"))
	if err != nil {
		return err
	}
	if _, err := images.CheckPins(lock, images.Spec{Binaries: bins}); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "the image lock pins these helpers")
	return nil
}
