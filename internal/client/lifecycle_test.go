package client_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sessioninit"
)

// recorder is a Reporter that keeps what a flow said, one line each.
type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
}

func (r *recorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n")
}

func (r *recorder) Begin(text string) client.Task      { r.add("begin " + text); return recTask{r, text} }
func (r *recorder) Step(st client.Status, text string) { r.add("step " + string(st) + " " + text) }
func (r *recorder) Note(text string)                   { r.add("note " + text) }
func (r *recorder) Detail(text string)                 { r.add("detail " + text) }

type recTask struct {
	r    *recorder
	text string
}

func (t recTask) Status(text string) { t.r.add("status " + text) }
func (t recTask) End(st client.Status, text string) {
	if text == "" {
		text = t.text
	}
	t.r.add("end " + string(st) + " " + text)
}

func TestRunLifecycle(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	create(t, s, "demo")
	rec := &recorder{}
	var hooks []string
	lh := client.LifecycleHooks{
		BeforeStart: func(context.Context, *client.Session) { hooks = append(hooks, "start") },
		BeforeStop:  func(_ context.Context, _ *client.Session, name string) { hooks = append(hooks, "stop "+name) },
	}
	run := func(method string, params any) *client.SandboxDetails {
		t.Helper()
		// One scope per action, as a front end that keeps its session
		// across actions has to.
		d, err := client.RunLifecycle(ctx, s.Scoped(method), rec, method, "demo", params, lh)
		if err != nil {
			t.Fatalf("%s: %v\n%s", method, err, rec.text())
		}
		return d
	}
	d := run(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "demo"})
	if d.Sandbox.ObservedRuntimeState != "RUNNING" || d.Agent == nil {
		t.Fatalf("after start: %+v", d.Sandbox)
	}
	if d := run(controlapi.MethodSandboxPause, controlapi.NameParams{Name: "demo"}); d.Sandbox.ObservedRuntimeState != "PAUSED" {
		t.Fatalf("after pause: %+v", d.Sandbox)
	}
	run(controlapi.MethodSandboxUnpause, controlapi.NameParams{Name: "demo"})
	if d := run(controlapi.MethodSandboxStop, controlapi.NameParams{Name: "demo"}); d.Sandbox.ObservedRuntimeState != "STOPPED" {
		t.Fatalf("after stop: %+v", d.Sandbox)
	}
	if got := strings.Join(hooks, ","); got != "start,stop demo" {
		t.Fatalf("hooks = %q", got)
	}
	out := rec.text()
	for _, want := range []string{"begin starting demo", "end ok started demo (fake)", "end ok paused demo", "end ok unpaused demo", "begin stopping demo", "end ok stopped demo"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	// A failure ends the step as failed and is returned as it came.
	_, err := client.RunLifecycle(ctx, s.Scoped("missing"), rec, controlapi.MethodSandboxStart, "nope", controlapi.StartParams{Name: "nope"}, client.LifecycleHooks{})
	if ops.CategoryOf(err) != ops.CategoryNotFound || !strings.Contains(rec.text(), "end failed starting nope") {
		t.Fatalf("start of a missing sandbox = %v\n%s", err, rec.text())
	}
}

func TestDestroyAndPurge(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	create(t, s, "demo")
	// Without purge the runtime goes and the data stays.
	res, err := client.Destroy(ctx, s.Scoped("destroy"), "demo", false, "", nil)
	if err != nil || res.SandboxDeleted || res.Name != "demo" {
		t.Fatalf("destroy = %+v, %v", res, err)
	}
	if rows, _ := client.ListSandboxes(ctx, s); len(rows) != 1 {
		t.Fatalf("the sandbox is gone after a destroy without purge: %v", rows)
	}
	plan, err := client.PurgePlan(ctx, s, "demo")
	if err != nil || plan.SandboxID == "" || len(plan.VolumesRemoved) == 0 {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	// A purge is refused by the daemon unless it names the sandbox it was
	// planned for: with another id, and with none at all, which must not
	// quietly become a destroy that leaves the data and reports success.
	for scope, confirm := range map[string]string{"wrong": "not-the-id", "empty": ""} {
		res, err := client.Destroy(ctx, s.Scoped(scope), "demo", true, confirm, nil)
		if err == nil || ops.CategoryOf(err) == ops.CategoryInternal {
			t.Fatalf("a purge confirmed with %q = %+v, %v", confirm, res, err)
		}
	}
	if rows, _ := client.ListSandboxes(ctx, s); len(rows) != 1 {
		t.Fatalf("a refused purge deleted the sandbox: %v", rows)
	}
	res, err = client.Destroy(ctx, s.Scoped("purge"), "demo", true, plan.SandboxID, nil)
	if err != nil || !res.SandboxDeleted {
		t.Fatalf("purge = %+v, %v", res, err)
	}
	if rows, _ := client.ListSandboxes(ctx, s); len(rows) != 0 {
		t.Fatalf("rows after the purge: %v", rows)
	}
}

func TestUncleanStopReason(t *testing.T) {
	code := func(n int) *int { return &n }
	if client.UncleanStopReason(false, true, code(137)) != "" {
		t.Fatal("a clean stop has no reason")
	}
	for want, got := range map[string]string{
		"memory":       client.UncleanStopReason(true, true, code(137)),
		"supervisor":   client.UncleanStopReason(true, false, code(sessioninit.ExitServiceKilled)),
		"grace period": client.UncleanStopReason(true, false, code(137)),
		"forced":       client.UncleanStopReason(true, false, code(0)),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("reason %q does not mention %q", got, want)
		}
	}
}

func TestCreateSandbox(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	for name, req := range map[string]client.NewSandbox{
		"a bare number":                      {Name: "7", Adapter: "fake"},
		"neither a name nor a project":       {Adapter: "fake"},
		"no agent and no project to name it": {Name: "demo"},
	} {
		if _, err := client.CreateSandbox(ctx, s, client.Discard, req, false, client.LifecycleHooks{}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
			t.Errorf("%s was not refused: %v", name, err)
		}
	}
	rec := &recorder{}
	d, err := client.CreateSandbox(ctx, s.Scoped("one"), rec, client.NewSandbox{Name: "demo", Adapter: "fake", Task: "say hello"}, false, client.LifecycleHooks{})
	if err != nil || d.Sandbox.Name != "demo" || d.Sandbox.ObservedRuntimeState != "STOPPED" || d.Task == nil {
		t.Fatalf("create = %+v, %v", d, err)
	}
	if got := rec.text(); got != "begin creating demo\nend ok created demo" {
		t.Fatalf("steps of a create:\n%s", got)
	}
	// With start the sandbox comes up as a second step, and the hook of a
	// start runs between the two.
	started := false
	rec = &recorder{}
	d, err = client.CreateSandbox(ctx, s.Scoped("two"), rec, client.NewSandbox{Name: "other", Adapter: "fake"}, true,
		client.LifecycleHooks{BeforeStart: func(context.Context, *client.Session) { started = true }})
	if err != nil || d.Sandbox.ObservedRuntimeState != "RUNNING" || !started {
		t.Fatalf("create and start = %+v, %v (hook %v)", d, err, started)
	}
	if got := rec.text(); !strings.HasPrefix(got, "begin creating other\nend ok created other\nbegin starting other") || !strings.HasSuffix(got, "end ok started other (fake)") {
		t.Fatalf("steps of a create with a start:\n%s", got)
	}
}

func TestHostGitIdentity(t *testing.T) {
	answers := map[string]string{
		"config --get user.name":                "Alice Example\n",
		"config --get user.email":               "alice@example.com\n",
		"config --show-origin --get user.email": "file:/home/alice/.gitconfig\talice@example.com\n",
	}
	run := func(_ context.Context, _ string, args ...string) (string, error) {
		out, ok := answers[strings.Join(args, " ")]
		if !ok {
			return "", errors.New("exit status 1")
		}
		return out, nil
	}
	id, file := client.HostGitIdentity(context.Background(), run, "/somewhere")
	if id == nil || id.Name != "Alice Example" || id.Email != "alice@example.com" || file != "/home/alice/.gitconfig" {
		t.Fatalf("identity = %+v from %q", id, file)
	}
	// Half an identity is none: a commit under a name without an email
	// would be the wrong fallback.
	delete(answers, "config --get user.email")
	if id, _ := client.HostGitIdentity(context.Background(), run, "/somewhere"); id != nil {
		t.Fatalf("an incomplete identity = %+v", id)
	}
}
