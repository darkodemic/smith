// Command smith-imagebuild is the release-time image pipeline. It reads the
// version lock, refuses unresolved pins, collects the Smith helper binaries
// for the build context and builds the requested recipe through the rootless
// Docker backend. It is a developer and release tool, not part of the
// sandbox workflow.
//
// It runs from three places (ADR-0017 D5, ADR-0042 D2). From a source tree
// (tarball mode, the default build) the recipes are images/<recipe>, the lock
// is images/versions.lock.yaml and the helpers are compiled from the tree
// into bin/linux-amd64 on every build, so the image never gets helpers older
// than the tree (T-0004). From an extracted release, which has the same
// layout without the sources, the helpers under bin/linux-amd64 are the
// prebuilt files the release shipped and the lock pins; the working
// directory has no go.mod, and `go build` is never run. From a distribution
// package (package mode, baked in through internal/paths) the recipes and
// the lock come from paths.Datadir, the helpers are the prebuilt files the
// package installed under paths.Libexecdir/image, and `go build` is never
// run either: neither a release nor a package host has the source tree or
// needs a Go toolchain.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend/docker"
	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/version"
	"github.com/darkodemic/smith/internal/vmimage"
)

// helperBinaries are the helpers the recipes copy into /usr/local/libexec of
// the image. The set is pinned as a whole under components.smith-helpers.
var helperBinaries = []string{"smith-session-init", "smith-connect", "smith-fake-agent", "smith-git-credential"}

// deps are the side-effecting operations run needs. They are injected so
// that tests can prove which of them an invocation performs, in particular
// when `go build` runs and when prebuilt helpers are used as they are.
type deps struct {
	stdout, stderr io.Writer
	// goBuild compiles ./cmd/<name> for linux/amd64 into out.
	goBuild func(name, out string) error
	// lookPath reports whether a program is on PATH (exec.LookPath).
	lookPath func(file string) (string, error)
	// sourceTree reports whether the working directory is the root of a
	// source tree, where the helpers can be compiled.
	sourceTree func() bool
	// revision describes the source tree the helpers are compiled from
	// (git describe), or "" when it cannot tell.
	revision func() string
	// build sends the spec to the daemon at endpoint and returns the image ID.
	build func(ctx context.Context, endpoint string, lock *imagelock.Lock, spec images.Spec) (string, error)
	// buildVM runs the build boot of the guest image (ADR-0037 D2).
	buildVM func(ctx context.Context, o vmimage.Options) (vmimage.Manifest, error)
	now     func() time.Time
}

func realDeps() deps {
	return deps{stdout: os.Stdout, stderr: os.Stderr, goBuild: goBuild, lookPath: exec.LookPath, sourceTree: inSourceTree, revision: treeRevision, build: buildOnDaemon, buildVM: vmimage.Build, now: time.Now}
}

func main() {
	os.Exit(run(os.Args[1:], realDeps()))
}

// defaults are the flag defaults for this build's install mode.
type defaults struct {
	lock, contextDir, helpersDir string
}

// defaultsFor returns the defaults for the mode baked into this binary. In
// tarball mode they are relative to the source tree, which the build needs
// anyway for the recipes: the lock next to those recipes is the one they
// were written against, so the copy setup installs under /etc/smith
// (for smithd and doctor on a host without the repository) is not used
// here. In package mode the package ships the repository's images/ tree as
// one directory under paths.Datadir, lock included at the same relative
// place, and owns the helpers under paths.Libexecdir/image.
func defaultsFor() defaults {
	if paths.Package() {
		return defaults{
			lock:       filepath.Join(paths.Datadir, "images", "versions.lock.yaml"),
			contextDir: filepath.Join(paths.Datadir, "images"),
			helpersDir: filepath.Join(paths.Libexecdir, "image"),
		}
	}
	return defaults{
		lock:       filepath.Join("images", "versions.lock.yaml"),
		contextDir: "images",
		helpersDir: filepath.Join("bin", "linux-amd64"),
	}
}

func run(args []string, d deps) int {
	if err := paths.Validate(); err != nil {
		fmt.Fprintln(d.stderr, err)
		return 1
	}
	def := defaultsFor()
	fs := flag.NewFlagSet("smith-imagebuild", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	endpoint := fs.String("docker-endpoint", defaultEndpoint(), "rootless Docker endpoint (unix://...)")
	lockPath := fs.String("lock", def.lock, "path to the version lock")
	contextDir := fs.String("context-dir", def.contextDir, "directory holding the recipe directories; the recipe argument selects <context-dir>/<recipe>")
	helpersDir := fs.String("helpers-dir", def.helpersDir, "directory of the helper binaries copied into the image. From a source tree the default directory is compiled again on every build; in an extracted release it holds the helpers the release shipped; a directory named here holds prebuilt helpers, used as they are when every one is present")
	tag := fs.String("tag", "", "image tag (default <image.name>-<recipe>:<image.tag> from the lock)")
	devHelpers := fs.Bool("allow-unpinned-helpers", false,
		"build even though components.smith-helpers is still PIN_REQUIRED, or the helpers do not match its pins; the image is labelled with the gap. Never use for a release build")
	skipBuild := fs.Bool("skip-go-build", false, "never compile helpers: use the ones in --helpers-dir as they are and refuse when one is missing (always so in package mode and in an extracted release)")
	printPins := fs.Bool("print-helper-pins", false, "hash the helpers in --helpers-dir, print the components.smith-helpers entry for the lock and exit")
	out := fs.String("out", "", "vm recipe: the directory that receives rootfs.qcow2, manifest.json and seed/ (default dist/images/vm/<tag> with ':' as '-')")
	baseCache := fs.String("base-cache", "", "vm recipe: where downloaded base images are kept by serial (default: <user cache dir>/smith/images)")
	vmMemory := fs.Int("vm-memory", 4096, "vm recipe: memory of the build boot in MiB")
	vmCPUs := fs.Int("vm-cpus", 4, "vm recipe: vCPUs of the build boot")
	replace := fs.Bool("replace", false, "vm recipe: replace an existing --out directory")
	printUserData := fs.Bool("print-user-data", false, "vm recipe: print the rendered cloud-config instead of building")
	printInputs := fs.Bool("print-inputs", false, "collect the helpers as a build would, then print the inputs the image would record (JSON) instead of building; smith install compares them with the image on the runtime daemon")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	explicitHelpers := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "helpers-dir" {
			explicitHelpers = true
		}
	})
	if *printPins {
		if fs.NArg() != 0 {
			fmt.Fprintln(d.stderr, "usage: smith-imagebuild --print-helper-pins [--helpers-dir DIR]")
			return 2
		}
		return printHelperPins(d, *helpersDir)
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(d.stderr, "usage: smith-imagebuild [flags] [--print-inputs] headless|interactive|vm")
		return 2
	}
	recipe := fs.Arg(0)
	if recipe == "" || strings.ContainsAny(recipe, `/\`) || strings.HasPrefix(recipe, ".") {
		fmt.Fprintf(d.stderr, "recipe %q must be a plain directory name under --context-dir\n", recipe)
		return 2
	}
	recipeDir := filepath.Join(*contextDir, recipe)
	if st, err := os.Stat(recipeDir); err != nil || !st.IsDir() {
		fmt.Fprintln(d.stderr, ops.New(ops.CategoryNotFound, "recipe directory not found: "+recipeDir).
			WithRemediation("pass --context-dir pointing at the directory that holds the recipe directories"))
		return ops.CategoryNotFound.ExitCode()
	}
	lock, err := imagelock.Load(*lockPath)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	if *tag == "" {
		*tag = images.DefaultTag(lock, recipe)
	}
	// With --print-inputs stdout carries only the JSON, with
	// --print-user-data only the cloud-config.
	log := d.stdout
	if *printInputs || *printUserData {
		log = d.stderr
	}
	bins, err := resolveHelpers(d, log, *helpersDir, explicitHelpers, *skipBuild)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	spec := images.Spec{Recipe: recipe, Dir: recipeDir, Tag: *tag, Binaries: bins, AllowUnpinnedHelpers: *devHelpers}
	if recipe == images.RecipeVM {
		return runVM(d, lock, spec, vmFlags{contextDir: *contextDir, out: *out, baseCache: *baseCache, memory: *vmMemory, cpus: *vmCPUs,
			replace: *replace, printInputs: *printInputs, printUserData: *printUserData, log: log})
	}
	if *printInputs {
		return printBuildInputs(d, lock, spec)
	}
	id, err := d.build(context.Background(), *endpoint, lock, spec)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	fmt.Fprintf(d.stdout, "built %s as %s\n", *tag, id)
	return 0
}

// vmFlags are the flags of the vm recipe.
type vmFlags struct {
	contextDir, out, baseCache string
	memory, cpus               int
	replace                    bool
	printInputs, printUserData bool
	log                        io.Writer
}

// runVM builds the guest image of the VM backend (ADR-0037 D2): a build
// boot of the pinned cloud image instead of a Docker build. The shared
// files come from the interactive recipe next to the vm one.
func runVM(d deps, lock *imagelock.Lock, spec images.Spec, f vmFlags) int {
	o := vmimage.Options{Lock: lock, Spec: spec, SharedDir: filepath.Join(f.contextDir, images.RecipeInteractive),
		OutDir: f.out, Replace: f.replace, CacheDir: f.baseCache, MemoryMiB: f.memory, CPUs: f.cpus, Log: f.log, Builder: version.Version}
	if o.OutDir == "" {
		o.OutDir = filepath.Join("dist", "images", "vm", strings.ReplaceAll(spec.Tag, ":", "-"))
	}
	if o.CacheDir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			cache = os.TempDir()
		}
		o.CacheDir = filepath.Join(cache, paths.DirName, "images")
	}
	switch {
	case f.printUserData:
		data, err := vmimage.RenderUserData(lock, spec.Dir)
		if err != nil {
			fmt.Fprintln(d.stderr, err)
			return ops.CategoryOf(err).ExitCode()
		}
		_, _ = d.stdout.Write(data)
		return 0
	case f.printInputs:
		report := images.InputsReport{Recipe: spec.Recipe, Tag: spec.Tag}
		p, err := vmimage.Prepare(o)
		if err != nil && !spec.AllowUnpinnedHelpers {
			report.Refused = ops.Coerce(err).Message
			o.Spec.AllowUnpinnedHelpers = true
			p, err = vmimage.Prepare(o)
		}
		if err != nil {
			fmt.Fprintln(d.stderr, err)
			return ops.CategoryOf(err).ExitCode()
		}
		report.Inputs = p.Inputs
		if err := json.NewEncoder(d.stdout).Encode(report); err != nil {
			fmt.Fprintln(d.stderr, err)
			return 1
		}
		return 0
	}
	m, err := d.buildVM(context.Background(), o)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	fmt.Fprintf(d.stdout, "built %s as %s in %s\n", m.Tag, m.Digest, o.OutDir)
	return 0
}

// resolveHelpers decides where the helper binaries come from and says so
// on log.
//
// In package mode they are the prebuilt files the package installed, and
// nothing is ever compiled: a package host has neither the source tree nor
// Go. From a source tree with the default directory the whole set is
// compiled on every build. That directory outlives the build that filled
// it, and reusing it gave an image an older smith-session-init than the
// tree it was built from (T-0004, the reference host 2026-10-11); with the Go build cache
// compiling an unchanged tree takes seconds.
//
// A working directory without go.mod is not a source tree: it is an
// extracted release (ADR-0042 D2), whose bin/linux-amd64 holds the helpers
// the release build compiled. They are used as they are and nothing is
// compiled, with or without Go on PATH, because there is nothing to compile
// from. What T-0004 guards against cannot happen there unnoticed: the lock
// of a release pins every helper, and the pipeline refuses one whose
// SHA-256 differs.
//
// A directory named with --helpers-dir, or --skip-go-build, means prebuilt
// helpers: they are used as they are when every one is present. Otherwise
// the whole set is compiled, all four at once so that the image never mixes
// helpers from two builds; that needs a source tree, Go on PATH and no
// --skip-go-build, and each of those is refused with its own message.
func resolveHelpers(d deps, log io.Writer, dir string, explicit, skipBuild bool) (map[string]string, error) {
	sourceTree := !paths.Package() && d.sourceTree()
	fromTree := sourceTree && !explicit && !skipBuild
	var problem *ops.Error
	if !fromTree {
		found, missing, err := locateHelpers(dir, helperBinaries)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			origin := ""
			switch {
			case paths.Package():
				origin = " (installed by the package of smith " + version.Version + ")"
			case !sourceTree && !explicit:
				origin = " (shipped with the release of smith " + version.Version + ")"
			}
			fmt.Fprintf(log, "helpers: using %d prebuilt binaries from %s%s\n", len(found), dir, origin)
			return found, nil
		}
		problem = ops.Newf(ops.CategoryPrecondition, "helper binaries missing from %s: %s", dir, strings.Join(missing, ", "))
		switch {
		case paths.Package():
			return nil, problem.WithRemediation("the package installs them under " + filepath.Join(paths.Libexecdir, "image") + "; reinstall it, or pass --helpers-dir pointing at helpers built with task image-helpers")
		case !sourceTree:
			return nil, problem.WithRemediation("the working directory has no go.mod, so it is not a source tree and nothing can be compiled here; a release ships the helpers under " + filepath.Join("bin", "linux-amd64") + ": run from the root of the extracted release (extract it again when files are missing) or of the source tree, or pass --helpers-dir pointing at helpers built with task image-helpers")
		case skipBuild:
			return nil, problem.WithRemediation("drop --skip-go-build to compile them, or run task image-helpers and pass --helpers-dir dist/image-bin")
		}
	}
	if _, err := d.lookPath("go"); err != nil {
		if fromTree {
			return nil, ops.New(ops.CategoryPrecondition, "no Go toolchain on PATH to compile the helper binaries from this source tree").
				WithRemediation("run it where Go is on PATH, or pass --skip-go-build to use the helpers already in " + dir + " (they may be older than the tree)")
		}
		return nil, problem.WithRemediation("no Go toolchain on PATH to compile them; run task image-helpers where Go is available and pass --helpers-dir")
	}
	from := "the source tree"
	if rev := d.revision(); rev != "" {
		from += " at " + rev
	}
	fmt.Fprintf(log, "helpers: compiling %s from %s into %s\n", strings.Join(helperBinaries, ", "), from, dir)
	out := make(map[string]string, len(helperBinaries))
	for _, name := range helperBinaries {
		path := filepath.Join(dir, name)
		if err := d.goBuild(name, path); err != nil {
			return nil, err
		}
		out[name] = path
	}
	return out, nil
}

// inSourceTree reports whether the working directory is the root of a
// source tree: it has a go.mod. Every default of tarball mode is relative
// to that root (images/, bin/linux-amd64, ./cmd/<helper> for the compile),
// so the working directory is where the question is asked. An extracted
// release has the same layout and no go.mod.
func inSourceTree() bool {
	st, err := os.Stat("go.mod")
	return err == nil && st.Mode().IsRegular()
}

// treeRevision describes the source tree in the working directory the way
// git describe does (v0.1.0-86-g5863435, -dirty with local changes), or ""
// outside a git checkout or without git.
func treeRevision() string {
	describe := exec.Command("git", "describe", "--tags", "--always", "--dirty")
	describe.Env = gitenv.Environ()
	out, err := describe.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// locateHelpers looks for the named helpers in dir and returns the ones
// present by path, plus the names that are absent. A helper must be a
// regular executable file: a symlink is refused, for the same reason the
// pipeline refuses symlinks in the build context (a file from outside the
// shipped directory must not enter the image unnoticed), and a file without
// an execute bit is refused rather than copied and chmod-ed, because that is
// not what the package or the compiler produced.
func locateHelpers(dir string, names []string) (found map[string]string, missing []string, err error) {
	found = make(map[string]string, len(names))
	for _, name := range names {
		path := filepath.Join(dir, name)
		st, statErr := os.Lstat(path)
		switch {
		case errors.Is(statErr, fs.ErrNotExist):
			missing = append(missing, name)
			continue
		case statErr != nil:
			return nil, nil, ops.Wrap(ops.CategoryPrecondition, statErr, "cannot stat helper binary "+path)
		case st.Mode()&fs.ModeSymlink != 0:
			return nil, nil, ops.New(ops.CategoryPolicy, "helper binary is a symlink: "+path).
				WithRemediation("ship the helpers as regular files; nothing outside --helpers-dir may enter the image")
		case !st.Mode().IsRegular():
			return nil, nil, ops.New(ops.CategoryPolicy, "helper binary is not a regular file: "+path)
		case st.Mode().Perm()&0o111 == 0:
			return nil, nil, ops.New(ops.CategoryPrecondition, "helper binary is not executable: "+path).
				WithRemediation("rebuild it (task image-helpers) or chmod 0755 the file")
		}
		found[name] = path
	}
	return found, missing, nil
}

// printHelperPins hashes the helpers in dir and prints the lock entry that
// pins them. The version and commit come from this binary's own build
// metadata, which `task build` injects; a release runs it from the same tree
// the helpers were built from, so they name that tree.
func printHelperPins(d deps, dir string) int {
	found, missing, err := locateHelpers(dir, helperBinaries)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	if len(missing) > 0 {
		err := ops.Newf(ops.CategoryPrecondition, "helper binaries missing from %s: %s", dir, strings.Join(missing, ", ")).
			WithRemediation("run task image-helpers and pass --helpers-dir dist/image-bin")
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	pins, err := images.HelperPins(found)
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	ver, commit := version.Version, version.Commit
	if ver == "dev" || commit == "none" || strings.HasSuffix(ver, "-dirty") {
		fmt.Fprintf(d.stderr, "warning: this smith-imagebuild reports version %s (commit %s); pins from a development or dirty tree must not enter a release lock\n", ver, commit)
	}
	fmt.Fprint(d.stdout, images.RenderHelperPins(pins, ver, commit, d.now().UTC().Format("2006-01-02")))
	return 0
}

// printBuildInputs prints the inputs a build of spec would record, as JSON
// on stdout, and builds nothing. When the pin policy would refuse that
// build only because of the helpers, the report says so and carries the
// inputs of the development build --allow-unpinned-helpers would make: a
// build the policy accepts without that flag leaves nothing unpinned and
// gets the same inputs either way, so the caller can still tell whether
// the image is current, and say what the build needs when it is not.
func printBuildInputs(d deps, lock *imagelock.Lock, spec images.Spec) int {
	report := images.InputsReport{Recipe: spec.Recipe, Tag: spec.Tag}
	p, err := images.Prepare(lock, spec)
	if err != nil && !spec.AllowUnpinnedHelpers {
		report.Refused = ops.Coerce(err).Message
		spec.AllowUnpinnedHelpers = true
		p, err = images.Prepare(lock, spec)
	}
	if err != nil {
		fmt.Fprintln(d.stderr, err)
		return ops.CategoryOf(err).ExitCode()
	}
	report.Inputs = p.Inputs
	if err := json.NewEncoder(d.stdout).Encode(report); err != nil {
		fmt.Fprintln(d.stderr, err)
		return 1
	}
	return 0
}

// goBuild compiles one helper for the image. The flags are the ones `task
// image-helpers` uses, so a helper compiled here and one compiled for a
// release from the same tree with the same Go are byte-identical:
// -trimpath drops the build directory, -buildvcs=false drops the commit and
// dirty state, -s -w drop the symbol and DWARF tables.
func goBuild(name, out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o750); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot create "+filepath.Dir(out))
	}
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w", "-o", out, "./cmd/"+name)
	cmd.Env = helperBuildEnv(os.Environ())
	// stdout carries the JSON of --print-inputs.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build %s: %w", name, err)
	}
	return nil
}

// helperBuildEnv is the environment of the helper build: the toolchain of
// go.mod, so that every machine compiles the same bytes and the helpers
// digest (T-0003) is stable, and none of the operator's own GOFLAGS,
// GOAMD64 or GOEXPERIMENT, which change the output without changing any
// input the digest sees.
func helperBuildEnv(environ []string) []string {
	drop := map[string]bool{"GOFLAGS": true, "GOAMD64": true, "GOEXPERIMENT": true, "GOTOOLCHAIN": true, "CGO_ENABLED": true, "GOOS": true, "GOARCH": true}
	env := make([]string, 0, len(environ)+6)
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if !drop[k] {
			env = append(env, kv)
		}
	}
	env = append(env, "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64", "GOFLAGS=", "GOAMD64=v1", "GOEXPERIMENT=")
	if tc := goModToolchain("go.mod"); tc != "" {
		env = append(env, "GOTOOLCHAIN="+tc)
	}
	return env
}

// goModToolchain returns the toolchain go.mod pins (its toolchain line, or
// go<version> from its go line), or "" when the file cannot be read.
func goModToolchain(path string) string {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return ""
	}
	goLine := ""
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		switch f[0] {
		case "toolchain":
			return f[1]
		case "go":
			goLine = f[1]
		}
	}
	if goLine == "" {
		return ""
	}
	return "go" + goLine
}

// buildOnDaemon runs the pipeline against the rootless daemon of the current
// user. The socket must belong to this uid and the daemon must be rootless;
// Probe refuses anything else, so the runtime account's daemon or a rootful
// daemon is never built into by accident.
func buildOnDaemon(ctx context.Context, endpoint string, lock *imagelock.Lock, spec images.Spec) (string, error) {
	uid, err := currentUID()
	if err != nil {
		return "", err
	}
	be, err := docker.New(docker.Options{Endpoint: endpoint, ExpectedDaemonUID: uid, StateDir: os.TempDir()})
	if err != nil {
		return "", err
	}
	if _, err := be.Probe(ctx); err != nil {
		return "", err
	}
	return images.Build(ctx, be, lock, spec)
}

func defaultEndpoint() string {
	if v := os.Getenv("SMITH_TEST_DOCKER_HOST"); v != "" {
		return v
	}
	return "unix:///run/user/" + strconv.Itoa(os.Getuid()) + "/docker.sock"
}

func currentUID() (int, error) {
	u, err := user.Current()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Uid)
}
