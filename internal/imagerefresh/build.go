package imagerefresh

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// Image labels the refresh reads and writes. The component labels are the
// ones the full build sets (images/interactive/Dockerfile).
const (
	LabelComponentPrefix = "smith.component."
	// LabelRefreshOf names the full build a refreshed image is a layer on.
	LabelRefreshOf = "smith.image.refresh-of"
	// LabelRefreshedAt is when the refreshed image was built (RFC 3339).
	LabelRefreshedAt = "smith.image.refreshed-at"
	// LabelAptSnapshot is the Ubuntu archive snapshot the full build
	// installed its apt packages from (T-0023); empty on a build that used
	// the live archive.
	LabelAptSnapshot = "smith.image.apt-snapshot"
	// LabelManagedSettings is the digest of Claude Code's managed settings
	// file the full build copied into the image (T-0025); empty on a build
	// from before the label existed.
	LabelManagedSettings = "smith.image.managed-settings"
)

// executables are where each component's executable lives in the image.
var executables = map[string]string{
	ClaudeCode: "/usr/local/bin/claude",
	CodexCLI:   "/usr/local/bin/codex",
	Herdr:      "/usr/local/bin/herdr",
	// The image's `hc` is a link to this file, so it follows a refresh.
	HerdrCore: "/usr/local/bin/herdr-core",
}

// ExecutableName is the file name of a component's executable: the one it
// has under /usr/local/bin in the image and in a tools generation of the VM
// backend (ADR-0037 D7), where the guest's links point.
func ExecutableName(component string) string {
	if p, ok := executables[component]; ok {
		return path.Base(p)
	}
	return component
}

// ImageState is the configured image as it is now.
type ImageState struct {
	Ref     string
	ImageID string
	// BaseID is the full build under the image: the image itself when it
	// was not refreshed.
	BaseID       string
	BaseVersions map[string]string
	// AptSnapshot is the full build's archive snapshot, from its label.
	AptSnapshot string
	// ManagedSettings is the digest of the managed settings file the full
	// build copied in, from its label (T-0025); empty on an older build.
	ManagedSettings string
	CurrentVersions map[string]string
	// RefreshedAt is set for a refreshed image.
	RefreshedAt time.Time
}

// ReadImageState inspects ref and, for a refreshed image, the full build
// under it.
func ReadImageState(ctx context.Context, b backend.ImageRefresher, ref string) (ImageState, error) {
	id, labels, err := b.ImageLabels(ctx, ref)
	if err != nil {
		return ImageState{}, err
	}
	st := ImageState{Ref: ref, ImageID: id, BaseID: id, CurrentVersions: componentVersions(labels), AptSnapshot: labels[LabelAptSnapshot], ManagedSettings: labels[LabelManagedSettings]}
	st.BaseVersions = st.CurrentVersions
	if base := labels[LabelRefreshOf]; base != "" {
		_, baseLabels, err := b.ImageLabels(ctx, base)
		if err != nil {
			return ImageState{}, ops.Wrap(ops.CategoryPrecondition, err, "the full build "+base+" under "+ref+" is gone").
				WithRemediation("`smith install` builds the full image again")
		}
		st.BaseID, st.BaseVersions, st.AptSnapshot, st.ManagedSettings = base, componentVersions(baseLabels), baseLabels[LabelAptSnapshot], baseLabels[LabelManagedSettings]
		st.RefreshedAt, _ = time.Parse(time.RFC3339, labels[LabelRefreshedAt])
	}
	return st, nil
}

func componentVersions(labels map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if name, ok := strings.CutPrefix(k, LabelComponentPrefix); ok && v != "" && v != "unknown" {
			out[name] = v
		}
	}
	return out
}

// BaseTag is the tag that keeps the full build under a refreshed image,
// so neither `docker image prune` nor smith gc takes it away.
func BaseTag(ref string) string { return ref + "-base" }

// CandidateTag is where a refreshed image waits for its smoke test.
func CandidateTag(ref string) string { return ref + "-candidate" }

// Result is a finished refresh.
type Result struct {
	// ImageID is the image ref now names; unchanged when nothing moved.
	ImageID string
	Built   bool
	// Smoke is the smoke test's output, for the record.
	Smoke string
}

// Apply makes a refreshed image from the outcomes of Check: one layer on
// the full build with every component whose target differs from it,
// committed from a container that never starts (no build, no network), a
// smoke test without network, and only then ref moves to the new image.
// Nothing changes when no component moves; a blocked component stops the
// build, so a component is never silently reverted to the full build's
// version.
func Apply(ctx context.Context, b backend.ImageRefresher, st ImageState, outcomes []Outcome, now time.Time, progress func(string)) (Result, error) {
	if progress == nil {
		progress = func(string) {}
	}
	if !AnyChange(outcomes) {
		return Result{ImageID: st.ImageID}, nil
	}
	if blocked := Blocked(outcomes); len(blocked) > 0 {
		return Result{}, ops.New(ops.CategoryPrecondition, "the refreshed image cannot be built:\n  - "+strings.Join(blocked, "\n  - "))
	}
	if err := b.TagImage(ctx, st.BaseID, BaseTag(st.Ref)); err != nil {
		return Result{}, err
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(writeExecutables(pw, outcomes, now)) }()
	progress("making the refreshed image: " + summary(outcomes))
	candidate := CandidateTag(st.Ref)
	id, err := b.CommitLayer(ctx, st.BaseID, executableDir, pr, refreshLabels(st.BaseID, outcomes, now), candidate)
	_ = pr.Close()
	if err != nil {
		return Result{}, err
	}
	progress("smoke test without network")
	code, out, err := b.RunImageOffline(ctx, id, []string{"/bin/sh", "-c", smokeScriptFor(outcomes)}, 5*time.Minute)
	if err == nil {
		err = checkSmoke(code, string(out), outcomes)
	}
	if err != nil {
		_ = b.UntagImage(context.WithoutCancel(ctx), candidate)
		return Result{}, err
	}
	if err := b.TagImage(ctx, id, st.Ref); err != nil {
		return Result{}, err
	}
	_ = b.UntagImage(ctx, candidate)
	return Result{ImageID: id, Built: true, Smoke: string(out)}, nil
}

// executableDir is where every refreshed component's executable lives.
const executableDir = "/usr/local/bin"

// refreshLabels are the labels of a refreshed image: each component's
// target version, the full build it is a layer on, and when it was made.
// The full build's other labels stay as they are.
func refreshLabels(baseID string, outcomes []Outcome, now time.Time) map[string]string {
	labels := map[string]string{LabelRefreshOf: baseID, LabelRefreshedAt: now.UTC().Format(time.RFC3339)}
	for _, o := range outcomes {
		if o.Absent {
			continue
		}
		labels[LabelComponentPrefix+o.Component] = o.Target
	}
	return labels
}

// writeExecutables streams a tar of the executables of every component
// whose target differs from the full build, with the release's companions
// under their own names, root-owned and 0755, read from the cache as they
// go and never held in memory (smithd runs under MemoryMax).
func writeExecutables(w io.Writer, outcomes []Outcome, now time.Time) error {
	tw := tar.NewWriter(w)
	for _, o := range outcomes {
		if o.Release == nil || o.Target == o.Base {
			continue
		}
		dest, ok := executables[o.Component]
		if !ok || path.Dir(dest) != executableDir {
			return fmt.Errorf("no executable path for %s", o.Component)
		}
		if err := addFile(tw, path.Base(dest), o.Release.Binary, now); err != nil {
			return err
		}
		names := make([]string, 0, len(o.Release.Companions))
		for name := range o.Release.Companions {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if err := addFile(tw, name, o.Release.Companions[name].Binary, now); err != nil {
				return err
			}
		}
	}
	return tw.Close()
}

func addFile(tw *tar.Writer, name, path string, now time.Time) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: info.Size(), ModTime: now, Typeflag: tar.TypeReg, Uid: 0, Gid: 0}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// smokeScript prints each component's version and the help Smith's
// adapters rely on. HOME is a scratch directory; there is no network.
//
// The last section checks that Claude Code still reads a claude.ai login in
// the shape smithd delivers it (ADR-0026 D4, D9): a credentials file with
// an access token and no refresh token, and the account block. The token is
// made up; `claude auth status` reads the files without a request
// (measured on 2.1.308, docs/observations/subscription-login-spike.md). The
// files go to /work, the smoke container's only writable path.
const smokeScript = `set -e
echo "== herdr"; /usr/local/bin/herdr --version
echo "== claude"; /usr/local/bin/claude --version
echo "== codex"; /usr/local/bin/codex --version
echo "== claude help"; /usr/local/bin/claude --help
echo "== codex help"; /usr/local/bin/codex --help
echo "== codex resume help"; /usr/local/bin/codex resume --help
echo "== codex mcp help"; /usr/local/bin/codex mcp --help
echo "== codex code-mode host"; test -x /usr/local/bin/codex-code-mode-host && echo present
echo "== herdr pane help"; /usr/local/bin/herdr pane --help
echo "== herdr workspace help"; /usr/local/bin/herdr workspace --help
echo "== herdr help"; /usr/local/bin/herdr --help
echo "== claude login"; d=$(mktemp -d /work/claude-login.XXXXXX)
( umask 077
  printf '%s' '{"claudeAiOauth":{"accessToken":"sk-ant-oat01-smith-smoke-not-a-token","expiresAt":4102444800000,"scopes":["user:inference","user:profile"],"subscriptionType":"team","rateLimitTier":"default_claude_max_5x"}}' > "$d/.credentials.json"
  printf '%s' '{"hasCompletedOnboarding":true,"oauthAccount":{"accountUuid":"00000000-0000-4000-8000-0000000000a1","organizationUuid":"00000000-0000-4000-8000-0000000000a2","emailAddress":"smoke@smith.invalid","organizationName":"Smith smoke"}}' > "$d/.claude.json" )
CLAUDE_CONFIG_DIR="$d" /usr/local/bin/claude auth status || true
`

// herdrCoreSmoke is the part of the smoke test for an image that carries
// herdr-core: the version through both names (the image's `hc` is a link)
// and the help of the commands the terminal adapter calls. None of them
// starts a core (measured on 0.1.21).
const herdrCoreSmoke = `echo "== herdr-core"; /usr/local/bin/herdr-core --version
echo "== hc"; /usr/local/bin/hc --version
echo "== herdr-core help"; /usr/local/bin/herdr-core --help
echo "== herdr-core run help"; /usr/local/bin/herdr-core run --help
echo "== herdr-core server help"; /usr/local/bin/herdr-core server --help
`

// herdrCoreSmokeExpect is smokeExpect for herdrCoreSmoke.
var herdrCoreSmokeExpect = map[string][]string{
	"herdr-core help":        {"run", "ls", "get", "kill", "rm", "attach", "connect", "server"},
	"herdr-core run help":    {"--bg", "--json", "--name", "--cwd", "--label", "--no-parent"},
	"herdr-core server help": {"start", "stop", "status"},
}

// carriesHerdrCore reports whether the image the outcomes describe has
// herdr-core: a full build made before ADR-0038 does not, and its smoke
// test must not look for it.
func carriesHerdrCore(outcomes []Outcome) bool {
	for _, o := range outcomes {
		if o.Component == HerdrCore {
			return !o.Absent
		}
	}
	return false
}

// smokeScriptFor is the smoke test of the image the outcomes describe.
func smokeScriptFor(outcomes []Outcome) string {
	if carriesHerdrCore(outcomes) {
		return smokeScript + herdrCoreSmoke
	}
	return smokeScript
}

// smokeExpect is what the smoke output must contain per section: the
// launch flags of the Claude adapter, the Codex subcommands and the Herdr
// commands the terminal adapter calls.
var smokeExpect = map[string][]string{
	"claude help":          {"--settings", "--setting-sources", "--mcp-config", "--add-dir", "--plugin-dir", "--model", "--resume", "--continue", "--session-id"},
	"codex help":           {"exec", "resume", "mcp"},
	"codex resume help":    {"--last"},
	"codex mcp help":       {"get", "--config"},
	"codex code-mode host": {"present"},
	"herdr pane help":      {"split", "rename", "run", "process-info", "close"},
	"herdr workspace help": {"list", "create"},
	"herdr help":           {"server stop", "status"},
	"claude login":         {`"loggedIn": true`, `"authMethod": "claude.ai"`, `"subscriptionType": "team"`, `"email": "smoke@smith.invalid"`},
}

func squashSpaces(s string) string { return strings.Join(strings.Fields(s), "") }

// checkSmoke reads the smoke output: every component reports its target
// version and every expected flag or subcommand is there.
func checkSmoke(code int, out string, outcomes []Outcome) error {
	sections := map[string]string{}
	current := ""
	for _, line := range strings.Split(out, "\n") {
		if name, ok := strings.CutPrefix(line, "== "); ok {
			current = name
			continue
		}
		sections[current] += line + "\n"
	}
	var problems []string
	if code != 0 {
		problems = append(problems, "the smoke test exited with "+strconv.Itoa(code))
	}
	versionSections := map[string][]string{ClaudeCode: {"claude"}, CodexCLI: {"codex"}, Herdr: {"herdr"}, HerdrCore: {"herdr-core", "hc"}}
	for _, o := range outcomes {
		if o.Absent {
			continue
		}
		for _, sec := range versionSections[o.Component] {
			if !strings.Contains(sections[sec], o.Target) {
				problems = append(problems, fmt.Sprintf("%s does not report version %s under %s: %q", o.Component, o.Target, sec, strings.TrimSpace(sections[sec])))
			}
		}
	}
	expect := map[string][]string{}
	for name, want := range smokeExpect {
		expect[name] = want
	}
	if carriesHerdrCore(outcomes) {
		for name, want := range herdrCoreSmokeExpect {
			expect[name] = want
		}
	}
	names := make([]string, 0, len(expect))
	for name := range expect {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, want := range expect[name] {
			// JSON answers are compared without spaces, so a change of
			// indentation is not a failure.
			if !strings.Contains(sections[name], want) && !strings.Contains(squashSpaces(sections[name]), squashSpaces(want)) {
				problems = append(problems, fmt.Sprintf("%s no longer mentions %q", name, want))
			}
		}
	}
	if len(problems) > 0 {
		return ops.New(ops.CategoryPrecondition, "the refreshed image failed its smoke test, so the image stays as it was:\n  - "+strings.Join(problems, "\n  - "))
	}
	return nil
}

// KeepPrevious is how many unused refreshed images a refresh leaves behind:
// the one the image tag named before, so an upgrade that rolls a sandbox
// back still finds the image it came from.
const KeepPrevious = 1

// Prune removes images an earlier refresh built that no tag names and no
// sandbox pins, except the newest keep of them (ADR-0027 D4.1, operator
// decision 2026-10-20: the refresh cleans up after itself; `smith gc`
// removes the kept one too). pinned reports whether a sandbox still pins an
// image ID. A removal that fails (a container still uses the image) is
// skipped and reported in PruneResult.Failed; the image stays for the next
// refresh or gc. So is one that does not finish within
// backend.RemoveImageTimeout: a daemon that never answers a delete must
// not hold the clean-up (T-0015).
func Prune(ctx context.Context, b backend.ImageRefresher, pinned func(id string) bool, keep int) (PruneResult, error) {
	var res PruneResult
	images, err := b.RefreshedImages(ctx)
	if err != nil {
		return res, err
	}
	var unused []backend.ImageInfo
	for _, img := range images {
		if len(img.Tags) == 0 && !pinned(img.ID) {
			unused = append(unused, img)
		}
	}
	sort.Slice(unused, func(i, j int) bool { return unused[i].Created.After(unused[j].Created) })
	for i, img := range unused {
		if i < keep {
			continue
		}
		rmCtx, cancel := context.WithTimeout(ctx, backend.RemoveImageTimeout)
		err := b.RemoveImage(rmCtx, img.ID)
		cancel()
		if err != nil {
			if res.Failed == nil {
				res.Failed = map[string]string{}
			}
			res.Failed[img.ID] = err.Error()
			continue
		}
		res.Removed = append(res.Removed, img.ID)
	}
	return res, nil
}

// PruneResult is what one clean-up did: the images it removed, and why
// each one it tried to remove stayed.
type PruneResult struct {
	Removed []string
	Failed  map[string]string
}
