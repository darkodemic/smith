package hcmachines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func record(machines ...RecordedMachine) *Record {
	rec := &Record{Version: recordVersion, Machines: map[string]RecordedMachine{}}
	for i, m := range machines {
		rec.Machines["core"+string(rune('1'+i))] = m
	}
	return rec
}

func kinds(actions []Action) string {
	var out []string
	for _, a := range actions {
		s := string(a.Kind) + " " + a.Name
		if a.Replaced {
			s += " (replaced)"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func TestPlan(t *testing.T) {
	app := Sandbox{Name: "app", ID: "sb1", Target: "smith-app", Running: true}
	owned := Machine{ID: "core1", Name: "app", Target: "smith-app"}
	rec := func() *Record { return record(RecordedMachine{Target: "smith-app", Name: "app", Sandbox: "sb1"}) }
	stopped := app
	stopped.Running = false
	again := app
	again.ID = "sb2"

	for name, tc := range map[string]struct {
		sandboxes []Sandbox
		machines  []Machine
		rec       *Record
		want      string
	}{
		"a running sandbox without a machine is added":  {[]Sandbox{app}, nil, record(), "add app"},
		"a sandbox that does not run gets none":         {[]Sandbox{stopped}, nil, record(), ""},
		"a machine of Smith's stays while it runs":      {[]Sandbox{app}, []Machine{owned}, rec(), ""},
		"and while it does not: there is no disable":    {[]Sandbox{stopped}, []Machine{owned}, rec(), ""},
		"a machine whose sandbox is gone is removed":    {nil, []Machine{owned}, rec(), "remove app"},
		"a sandbox created again gets a new machine":    {[]Sandbox{again}, []Machine{owned}, rec(), "remove app (replaced), add app"},
		"created again and stopped: only the removal":   {[]Sandbox{{Name: "app", ID: "sb2", Target: "smith-app"}}, []Machine{owned}, rec(), "remove app (replaced)"},
		"the operator's machine at the alias counts":    {[]Sandbox{app}, []Machine{{ID: "x", Name: "mine", Target: "smith-app"}}, record(), ""},
		"the operator's machine is never removed":       {nil, []Machine{{ID: "x", Name: "mine", Target: "smith-app"}}, record(), ""},
		"a --via machine is not at the alias":           {[]Sandbox{app}, []Machine{{ID: "x", Name: "v", Target: "smith-app", Via: true}}, record(), "add app"},
		"a recorded id at another target is not owned":  {nil, []Machine{{ID: "core1", Name: "app", Target: "elsewhere"}}, rec(), ""},
		"removals come first, each kind by target":      {[]Sandbox{{Name: "b", Target: "smith-b", Running: true}, {Name: "a", Target: "smith-a", Running: true}}, []Machine{owned}, rec(), "remove app, add a, add b"},
		"a renamed machine is removed by its new name":  {nil, []Machine{{ID: "core1", Name: "renamed", Target: "smith-app"}}, rec(), "remove renamed"},
		"an old record without a sandbox id is trusted": {[]Sandbox{again}, []Machine{owned}, record(RecordedMachine{Target: "smith-app", Name: "app"}), ""},
	} {
		if got := kinds(Plan(tc.sandboxes, tc.machines, tc.rec)); got != tc.want {
			t.Errorf("%s: plan = %q, want %q", name, got, tc.want)
		}
	}

	add := Plan([]Sandbox{app}, nil, record())[0]
	if add.Target != "smith-app" || add.Sandbox != "sb1" || add.ID != "" {
		t.Fatalf("add = %+v", add)
	}
}

func TestForeign(t *testing.T) {
	rec := record(RecordedMachine{Target: "smith-app", Name: "app"})
	machines := []Machine{
		{ID: "core1", Name: "app", Target: "smith-app"},
		{ID: "x", Name: "mine", Target: "smith-web"},
		{ID: "y", Name: "box", Target: "workbox"},
		{ID: "z", Name: "via", Target: "smith-via", Via: true},
	}
	got := Foreign(machines, "smith-", rec)
	if len(got) != 1 || got[0].Name != "mine" {
		t.Fatalf("foreign = %+v", got)
	}
	if got := Foreign(machines, "", rec); got != nil {
		t.Fatalf("without a prefix nothing is foreign: %+v", got)
	}
}

func TestRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "herdr-core-machines.json")
	rec, err := LoadRecord(path)
	if err != nil || !rec.Empty() {
		t.Fatalf("a missing record: %+v, %v", rec, err)
	}
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	rec.Add(Machine{ID: "core1", Name: "app", Target: "smith-app"}, "sb1", now)
	rec.Add(Machine{ID: "core2", Name: "web", Target: "smith-web"}, "sb2", now)
	rec.Decline("smith-old", Declined{Sandbox: "sb3", Local: "0.2.0", Remote: "0.1.21", Reason: "too old", At: now})
	rec.Decline("smith-app", Declined{Sandbox: "sb1", Local: "0.2.0", Remote: "0.1.21", Reason: "name taken", At: now})
	if err := rec.Save(path); err != nil {
		t.Fatal(err)
	}
	back, err := LoadRecord(path)
	if err != nil || !reflect.DeepEqual(back, rec) {
		t.Fatalf("round trip: %+v, %v\nwant %+v", back, err, rec)
	}

	// The same sandbox and versions: declined. Anything else: tried again.
	if reason, ok := back.DeclinedFor("smith-app", "sb1", "0.2.0", "0.1.21"); !ok || reason != "name taken" {
		t.Fatalf("declined = %q, %v", reason, ok)
	}
	for _, c := range [][3]string{{"sb9", "0.2.0", "0.1.21"}, {"sb1", "0.2.1", "0.1.21"}, {"sb1", "0.2.0", "0.2.0"}} {
		if _, ok := back.DeclinedFor("smith-app", c[0], c[1], c[2]); ok {
			t.Fatalf("still declined after a change: %v", c)
		}
	}
	if !back.Allow("smith-app") || back.Allow("smith-app") {
		t.Fatal("Allow reports whether there was a declined add")
	}

	// hc no longer lists core2 (the operator removed it), and the sandbox
	// behind smith-old is gone.
	changed := back.Prune([]Machine{{ID: "core1"}}, []Sandbox{{Target: "smith-app"}})
	if !changed || len(back.Machines) != 1 || len(back.Declined) != 0 {
		t.Fatalf("after the prune: %+v", back)
	}
	if back.Prune([]Machine{{ID: "core1"}}, []Sandbox{{Target: "smith-app"}}) {
		t.Fatal("a second prune changes nothing")
	}
	back.Remove("core1")
	if !back.Empty() {
		t.Fatalf("not empty: %+v", back)
	}
}

// The JSON below is what herdr-core 0.1.21 printed in a container with two
// sessions (22 November 2026), the hostnames and ids shortened.
func TestCLI(t *testing.T) {
	var calls []string
	answers := map[string]string{
		"machine ls --json":                       `{"machines":[{"host":"box","id":"5e653c64","keeps_running_after_logout":null,"logout_linger_user":null,"name":"app","session":"default","state":"connected","target":"smith-app","temporary":false,"version":"0.1.21","via":false}]}`,
		"machine add smith-web --name web --json": `{"host":"box","id":"77aa","keeps_running_after_logout":null,"logout_linger_user":null,"name":"web","session":"default","target":"smith-web","temporary":false,"version":"0.1.21","via":false}`,
		"machine rm app --json":                   `{"removed":"app"}`,
	}
	cli := CLI{Path: "hc", Run: func(_ context.Context, argv []string) ([]byte, error) {
		call := strings.Join(argv[1:], " ")
		calls = append(calls, call)
		out, ok := answers[call]
		if !ok {
			return nil, ParseError(`{"error":{"hint":"no machines yet: hc machine add <ssh-target>","kind":"machine_unknown","message":"unknown machine \"nope\""}}`)
		}
		return []byte(out), nil
	}}
	ctx := context.Background()
	machines, err := cli.List(ctx)
	if err != nil || len(machines) != 1 || machines[0] != (Machine{ID: "5e653c64", Name: "app", Target: "smith-app", Session: "default", State: "connected", Version: "0.1.21"}) {
		t.Fatalf("list = %+v, %v", machines, err)
	}
	m, err := cli.Add(ctx, "smith-web", "web")
	if err != nil || m.ID != "77aa" || m.Name != "web" {
		t.Fatalf("add = %+v, %v", m, err)
	}
	if err := cli.Remove(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	var hcErr *Error
	if err := cli.Remove(ctx, "nope"); !errors.As(err, &hcErr) || hcErr.Kind != "machine_unknown" || hcErr.Lasting() {
		t.Fatalf("remove of an unknown machine: %v", err)
	}
	// Smith never lets hc copy itself to the other side, and marks nothing
	// as temporary.
	for _, c := range calls {
		if strings.Contains(c, "--install") || strings.Contains(c, "--temp") || strings.Contains(c, "--session") {
			t.Fatalf("unexpected flag in %q", c)
		}
	}

	bad := CLI{Path: "hc", Run: func(context.Context, []string) ([]byte, error) { return []byte(`{}`), nil }}
	if _, err := bad.Add(ctx, "smith-web", "web"); err == nil {
		t.Fatal("an add without an id in its answer must fail")
	}
}

func TestParseError(t *testing.T) {
	stderr := "hc: no systemd user manager here: the core ends with whatever started it\n" +
		`{"error":{"hint":"rename it: hc machine rename box <name>","kind":"already_added","message":"that core is already added as box"}}` + "\n"
	e := ParseError(stderr)
	if e == nil || e.Kind != "already_added" || e.Error() != "that core is already added as box" || !e.Lasting() {
		t.Fatalf("error = %+v", e)
	}
	for kind, lasting := range map[string]bool{"name_taken": true, "hc_missing": true, "unreachable": false, "needs_login": false} {
		if got := (&Error{Kind: kind}).Lasting(); got != lasting {
			t.Errorf("%s lasting = %v", kind, got)
		}
	}
	if e := ParseError("ssh: connect to host box port 22: Connection refused"); e != nil {
		t.Fatalf("plain text is not an hc error: %+v", e)
	}
}

// TestRunWithoutATerminal runs a real process through the CLI: it gets no
// stdin, and its last line is the failure when it prints no error object.
func TestRunWithoutATerminal(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "hc")
	writeScript(t, script, "#!/bin/sh\nif read -r line; then echo \"got input\"; exit 0; fi\necho 'first line' >&2\necho 'ssh: Could not resolve hostname smith-app' >&2\nexit 1\n")
	err := CLI{Path: script}.Remove(context.Background(), "app")
	if err == nil || err.Error() != "ssh: Could not resolve hostname smith-app" {
		t.Fatalf("error = %v", err)
	}

	writeScript(t, script, "#!/bin/sh\nsleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = CLI{Path: script}.Add(ctx, "smith-app", "app")
	if err == nil || !strings.Contains(err.Error(), "hc machine add did not finish within") || time.Since(start) > 10*time.Second {
		t.Fatalf("timeout: %v after %s", err, time.Since(start))
	}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestRealHC runs the wrapper against a real herdr-core, named by
// SMITH_TEST_HC. It is skipped without one: any hc call starts a core, so
// the caller chooses the session (HC_SESSION, XDG_STATE_HOME) and stops it.
func TestRealHC(t *testing.T) {
	path := os.Getenv("SMITH_TEST_HC")
	if path == "" {
		t.Skip("SMITH_TEST_HC names no herdr-core binary")
	}
	cli := CLI{Path: path}
	ctx := context.Background()
	machines, err := cli.List(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	t.Logf("machines: %+v", machines)
	var hcErr *Error
	if err := cli.Remove(ctx, "smith-no-such-machine"); !errors.As(err, &hcErr) || hcErr.Kind != "machine_unknown" {
		t.Fatalf("remove of an unknown machine: %#v", err)
	}
	// Without a terminal hc never offers to copy itself: a target that
	// cannot be reached fails, and quickly.
	start := time.Now()
	_, err = cli.Add(ctx, "smith-no-such-host.invalid", "smith-no-such-machine")
	if err == nil {
		t.Fatal("an add to a host that does not exist succeeded")
	}
	t.Logf("add failed after %s: %#v", time.Since(start).Round(time.Millisecond), err)
	if after, err := cli.List(ctx); err != nil || len(after) != len(machines) {
		t.Fatalf("the failed add left a machine: %+v, %v", after, err)
	}
}
