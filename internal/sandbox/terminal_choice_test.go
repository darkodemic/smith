package sandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/terminal/herdrcore"
	"github.com/darkodemic/smith/internal/terminal/herdrtui"
)

// TestTerminalIdentifiersMatchTheProviders: the configuration package
// repeats the provider names because it imports no provider.
func TestTerminalIdentifiersMatchTheProviders(t *testing.T) {
	if config.TerminalHerdrTUI != herdrtui.Name || config.TerminalHerdrCore != herdrcore.Name {
		t.Fatalf("configuration says %q and %q, the providers %q and %q", config.TerminalHerdrTUI, config.TerminalHerdrCore, herdrtui.Name, herdrcore.Name)
	}
}

// TestTerminalComesFromRequestThenProjectThenConfig is the order of
// ADR-0038 D3, most specific first.
func TestTerminalComesFromRequestThenProjectThenConfig(t *testing.T) {
	interactive := func() *config.Config {
		cfg := config.Default()
		cfg.SandboxDefaults.Profile = string(backend.ProfileInteractive)
		return cfg
	}
	project := store.ProjectDefaults{Terminal: config.TerminalHerdrCore}
	cases := []struct {
		name    string
		cfg     string
		req     CreateRequest
		project *store.ProjectDefaults
		want    string
	}{
		{name: "nothing set", want: config.TerminalHerdrTUI},
		{name: "configuration default", cfg: config.TerminalHerdrCore, want: config.TerminalHerdrCore},
		{name: "project over configuration", project: &project, want: config.TerminalHerdrCore},
		{name: "request over project", req: CreateRequest{Terminal: config.TerminalHerdrTUI}, project: &project, want: config.TerminalHerdrTUI},
		{name: "request over configuration", cfg: config.TerminalHerdrCore, req: CreateRequest{Terminal: config.TerminalHerdrTUI}, want: config.TerminalHerdrTUI},
	}
	for _, c := range cases {
		cfg := interactive()
		if c.cfg != "" {
			cfg.Terminal.Provider = c.cfg
		}
		req := c.req
		req.Name, req.Adapter = "demo", "fake"
		if c.project != nil {
			req = ApplyProjectDefaults(req, *c.project)
		}
		p, err := ResolvePolicy(req, cfg, testCaps())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.Terminal != c.want || p.TerminalProvider() != c.want {
			t.Errorf("%s: terminal = %q (provider %q), want %q", c.name, p.Terminal, p.TerminalProvider(), c.want)
		}
	}
	if _, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Terminal: "tmux"}, interactive(), testCaps()); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("unknown terminal: %v", err)
	}
}

// TestHeadlessSandboxHasNoTerminal: asking for one is an error, a project's
// default is not, because the project also has interactive sandboxes.
func TestHeadlessSandboxHasNoTerminal(t *testing.T) {
	cfg := config.Default()
	cfg.SandboxDefaults.Profile = string(backend.ProfileHeadless)
	cfg.Terminal.Provider = config.TerminalHerdrCore
	p, err := ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake"}, cfg, testCaps())
	if err != nil || p.Terminal != "" || p.TerminalProvider() != "" {
		t.Fatalf("headless policy = %+v, %v", p, err)
	}
	fromProject := ApplyProjectDefaults(CreateRequest{Name: "demo", Adapter: "fake"}, store.ProjectDefaults{Terminal: config.TerminalHerdrCore})
	if p, err := ResolvePolicy(fromProject, cfg, testCaps()); err != nil || p.Terminal != "" {
		t.Fatalf("headless sandbox of a project with a default terminal = %+v, %v", p, err)
	}
	_, err = ResolvePolicy(CreateRequest{Name: "demo", Adapter: "fake", Terminal: config.TerminalHerdrCore}, cfg, testCaps())
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "runs no terminal") {
		t.Fatalf("--terminal on a headless sandbox: %v", err)
	}
}

// TestVMSandboxTakesTheTerminalLikeAContainer (ADR-0038 D9): the choice is
// resolved the same way on the VM backend; whether the guest image can run
// the terminal is the backend's answer (TestVMBackendAnswersForItsTerminal).
func TestVMSandboxTakesTheTerminalLikeAContainer(t *testing.T) {
	vm := func() *config.Config {
		cfg := config.Default()
		cfg.Backends.QEMU.Enabled = true
		return cfg
	}
	req := CreateRequest{Name: "demo", Adapter: "fake", Profile: "vm"}
	if p, err := ResolvePolicy(req, vm(), testCaps()); err != nil || p.Terminal != config.TerminalHerdrTUI {
		t.Fatalf("vm sandbox = %+v, %v", p, err)
	}
	asked := req
	asked.Terminal = config.TerminalHerdrCore
	fromProject := ApplyProjectDefaults(req, store.ProjectDefaults{Terminal: config.TerminalHerdrCore})
	fromConfig := vm()
	fromConfig.Terminal.Provider = config.TerminalHerdrCore
	for name, c := range map[string]struct {
		req CreateRequest
		cfg *config.Config
	}{
		"request":       {asked, vm()},
		"project":       {fromProject, vm()},
		"configuration": {req, fromConfig},
	} {
		p, err := ResolvePolicy(c.req, c.cfg, testCaps())
		if err != nil || p.Profile != backend.ProfileVMIsolated || p.TerminalProvider() != config.TerminalHerdrCore {
			t.Errorf("herdr-core from the %s on a vm sandbox = %+v, %v", name, p, err)
		}
	}
	// A request still wins over a herdr-core default.
	out := req
	out.Terminal = config.TerminalHerdrTUI
	if p, err := ResolvePolicy(out, fromConfig, testCaps()); err != nil || p.Terminal != config.TerminalHerdrTUI {
		t.Fatalf("vm sandbox with --terminal herdr-tui = %+v, %v", p, err)
	}
}

// terminalAnswer is a backend that answers for its terminals itself, as
// the VM backend does.
type terminalAnswer struct {
	backend.Backend
	err   error
	asked []string
}

func (b *terminalAnswer) SupportsTerminal(_ context.Context, image, terminal string) error {
	b.asked = append(b.asked, image+" "+terminal)
	return b.err
}

// TestVMBackendAnswersForItsTerminal: a backend with its own answer is
// asked instead of the image's labels, and its refusal is the operator's
// error.
func TestVMBackendAnswersForItsTerminal(t *testing.T) {
	h := newHarness(t)
	be := &terminalAnswer{Backend: h.be}
	svc, err := New(Options{Store: h.st, Backend: be, Adapters: h.svc.adapters, Config: h.cfg, Holder: "test-daemon"})
	if err != nil {
		t.Fatal(err)
	}
	core := Policy{Profile: backend.ProfileVMIsolated, Terminal: config.TerminalHerdrCore}
	if err := svc.requireTerminalImage(h.ctx, core, "sha256:guest"); err != nil || len(be.asked) != 1 || be.asked[0] != "sha256:guest "+config.TerminalHerdrCore {
		t.Fatalf("a backend that can run it: %v, asked %v", err, be.asked)
	}
	be.err = ops.New(ops.CategoryPrecondition, "the guest image cannot run herdr-core")
	if err := svc.requireTerminalImage(h.ctx, core, "sha256:guest"); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a backend that cannot run it: %v", err)
	}
	// Herdr TUI needs no answer.
	if err := svc.requireTerminalImage(h.ctx, Policy{Profile: backend.ProfileVMIsolated}, "sha256:guest"); err != nil || len(be.asked) != 2 {
		t.Fatalf("herdr-tui: %v, asked %v", err, be.asked)
	}
}

// TestRuntimeSpecNamesTheTerminal: every interactive runtime's spec names
// its terminal, which is how a VM guest learns it (the session document).
func TestRuntimeSpecNamesTheTerminal(t *testing.T) {
	h := newHarness(t)
	sess, run := &store.Sandbox{ID: "s1", Name: "demo"}, &store.Run{ID: "r1"}
	for _, c := range []struct {
		policy Policy
		want   string
	}{
		{Policy{Profile: backend.ProfileVMIsolated, Terminal: config.TerminalHerdrCore}, config.TerminalHerdrCore},
		{Policy{Profile: backend.ProfileVMIsolated}, config.TerminalHerdrTUI},
		{Policy{Profile: backend.ProfileInteractive, Terminal: config.TerminalHerdrCore}, config.TerminalHerdrCore},
		{Policy{Profile: backend.ProfileHeadless}, ""},
	} {
		spec := h.svc.spec(sess, run, c.policy, nil)
		if spec.Terminal != c.want {
			t.Errorf("%s/%q: spec terminal = %q, want %q", c.policy.Profile, c.policy.Terminal, spec.Terminal, c.want)
		}
		// The --terminal argument is the container supervisor's.
		if c.policy.Profile == backend.ProfileVMIsolated && hasFlag(spec.Args, "--terminal") {
			t.Errorf("vm arguments = %v", spec.Args)
		}
	}
}

// TestPolicyWithoutATerminalReadsAsHerdrTUI: every sandbox created before
// there was a choice ran Herdr TUI.
func TestPolicyWithoutATerminalReadsAsHerdrTUI(t *testing.T) {
	if got := (Policy{Profile: backend.ProfileInteractive}).TerminalProvider(); got != config.TerminalHerdrTUI {
		t.Fatalf("interactive policy without the field = %q", got)
	}
	if got := (Policy{Profile: backend.ProfileVMIsolated}).TerminalProvider(); got != config.TerminalHerdrTUI {
		t.Fatalf("vm policy without the field = %q", got)
	}
	if got := (Policy{Profile: backend.ProfileHeadless, Terminal: config.TerminalHerdrCore}).TerminalProvider(); got != "" {
		t.Fatalf("headless policy = %q", got)
	}
}

// TestRuntimeArgumentsNameOnlyANonDefaultTerminal: an image built before
// the supervisor knew --terminal must keep starting.
func TestRuntimeArgumentsNameOnlyANonDefaultTerminal(t *testing.T) {
	h := newHarness(t)
	sess, run := &store.Sandbox{ID: "s1", Name: "demo"}, &store.Run{ID: "r1"}
	for _, p := range []Policy{
		{Profile: backend.ProfileInteractive},
		{Profile: backend.ProfileInteractive, Terminal: config.TerminalHerdrTUI},
		{Profile: backend.ProfileHeadless},
	} {
		if args := h.svc.spec(sess, run, p, nil).Args; hasFlag(args, "--terminal") {
			t.Errorf("%s/%q: arguments = %v", p.Profile, p.Terminal, args)
		}
	}
	args := h.svc.spec(sess, run, Policy{Profile: backend.ProfileInteractive, Terminal: config.TerminalHerdrCore}, nil).Args
	if flagValue(args, "--terminal") != config.TerminalHerdrCore || flagValue(args, "--profile") != string(backend.ProfileInteractive) {
		t.Fatalf("herdr-core arguments = %v", args)
	}
}

// TestLauncherFollowsTheSandboxTerminal: the policy names the provider, a
// provider without its own launcher gets the daemon's one terminal
// launcher, and a headless sandbox the supervisor launcher.
func TestLauncherFollowsTheSandboxTerminal(t *testing.T) {
	h := newHarness(t)
	tui, core, only := TerminalLauncher{User: "tui"}, TerminalLauncher{User: "core"}, TerminalLauncher{User: "only"}
	svc, err := New(Options{Store: h.st, Backend: h.be, Adapters: h.svc.adapters, Config: h.cfg, Holder: "test-daemon",
		TerminalLauncher:  only,
		TerminalLaunchers: map[string]AgentLauncher{config.TerminalHerdrTUI: tui, config.TerminalHerdrCore: core}})
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.launcherFor(Policy{Profile: backend.ProfileInteractive}); got != AgentLauncher(tui) {
		t.Errorf("policy without a terminal = %+v", got)
	}
	if got := svc.launcherFor(Policy{Profile: backend.ProfileInteractive, Terminal: config.TerminalHerdrCore}); got != AgentLauncher(core) {
		t.Errorf("herdr-core policy = %+v", got)
	}
	if got := svc.launcherFor(Policy{Profile: backend.ProfileHeadless, Terminal: config.TerminalHerdrCore}); got != svc.launcher {
		t.Errorf("headless policy = %+v", got)
	}
	bare, err := New(Options{Store: h.st, Backend: h.be, Adapters: h.svc.adapters, Config: h.cfg, Holder: "test-daemon", TerminalLauncher: only})
	if err != nil {
		t.Fatal(err)
	}
	if got := bare.launcherFor(Policy{Profile: backend.ProfileInteractive, Terminal: config.TerminalHerdrCore}); got != AgentLauncher(only) {
		t.Errorf("a daemon with one terminal launcher = %+v", got)
	}
}

// TestHerdrCoreSandboxNeedsAnImageThatCarriesIt: the refusal comes at
// create and again at start (the image of a sandbox can change), before a
// runtime exists.
func TestHerdrCoreSandboxNeedsAnImageThatCarriesIt(t *testing.T) {
	h, _ := newTerminalHarness(t)
	req := CreateRequest{Name: "demo", Adapter: "fake", Project: "demo", Terminal: config.TerminalHerdrCore}
	_, err := h.svc.Create(h.ctx, h.oc(), req)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "does not carry herdr-core") {
		t.Fatalf("create on an image without herdr-core: %v", err)
	}
	if _, err := h.st.GetSandboxByName(h.ctx, "demo"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("the refused create left a sandbox: %v", err)
	}

	h.be.SetImageLabels(h.cfg.SandboxDefaults.Image, map[string]string{herdrCoreImageLabel: "0.1.21"})
	created, err := h.svc.Create(h.ctx, h.oc(), req)
	if err != nil {
		t.Fatalf("create on an image with herdr-core: %v", err)
	}
	if created.TerminalProvider != config.TerminalHerdrCore {
		t.Fatalf("terminal provider of the created sandbox = %q", created.TerminalProvider)
	}
	rows, err := h.svc.List(h.ctx)
	if err != nil || len(rows) != 1 || rows[0].Terminal != config.TerminalHerdrCore {
		t.Fatalf("list = %+v, %v", rows, err)
	}

	// The image loses the label (an upgrade to an older build would do
	// that): the start is refused and nothing was started.
	h.be.SetImageLabels(h.cfg.SandboxDefaults.Image, map[string]string{})
	_, err = h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(ops.Coerce(err).Remediation, "smith upgrade") {
		t.Fatalf("start on an image without herdr-core: %v", err)
	}
	after, err := h.svc.Inspect(h.ctx, "demo")
	if err != nil || after.Run != nil || RuntimeState(after.Sandbox.ObservedRuntimeState) == RuntimeRunning {
		t.Fatalf("after the refused start: %+v, %v", after, err)
	}

	// A Herdr TUI sandbox asks nothing of the labels.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "tui", Adapter: "fake", Project: "demo"}); err != nil {
		t.Fatalf("herdr-tui sandbox on the same image: %v", err)
	}
}

// TestInspectWarnsAboutAHerdrCoreBuildInTheHome (ADR-0038 D7): a client's
// `hc machine update` leaves herdr-core and its hc link in ~/.local/bin.
func TestInspectWarnsAboutAHerdrCoreBuildInTheHome(t *testing.T) {
	h, _ := newTerminalHarness(t)
	h.be.SetImageLabels(h.cfg.SandboxDefaults.Image, map[string]string{herdrCoreImageLabel: "0.1.21"})
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Project: "demo", Terminal: config.TerminalHerdrCore}); err != nil {
		t.Fatal(err)
	}
	h.start("demo", true)
	var tested []string
	h.be.Handle("/bin/sh", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		bin := cmd.Argv[len(cmd.Argv)-1]
		tested = append(tested, bin)
		if strings.HasSuffix(bin, "/herdr-core") {
			return backend.ExecResult{}, nil
		}
		return backend.ExecResult{ExitCode: 1}, nil
	})
	info, err := h.svc.InspectChecked(h.ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tested, " ") != "/home/dev/.local/bin/herdr-core /home/dev/.local/bin/hc" {
		t.Fatalf("files tested = %v", tested)
	}
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "/home/dev/.local/bin/herdr-core comes before the image's /usr/local/bin/herdr-core") {
		t.Fatalf("warnings = %v", info.Warnings)
	}
}
