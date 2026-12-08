package herdrmachines

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// recorded is a record of every profile the alias rule owns, as the first
// sync with a record adopts them.
func recorded(profiles []Profile) *Record {
	rec := &Record{Version: recordVersion, Profiles: map[string]RecordedProfile{}}
	rec.Adopt(profiles, "smith-", time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC))
	return rec
}

func TestPlan(t *testing.T) {
	sandboxes := []Sandbox{
		{Name: "app-1", Target: "smith-app-1", Running: true},      // no profile yet: add
		{Name: "app-2", Target: "smith-app-2", Running: false},     // stopped, no profile: nothing
		{Name: "app-3", Target: "smith-app-3", Running: true},      // disabled profile: enable
		{Name: "app-4", Target: "smith-app-4", Running: false},     // enabled profile: disable
		{Name: "app-5", Target: "smith-app-5", Running: true},      // in step
		{Name: "other-1", Target: "smith-other-1", Running: false}, // disabled and stopped: in step
	}
	profiles := []Profile{
		{ID: "p3", Label: "app-3", Target: "smith-app-3", Session: Session, Enabled: false},
		{ID: "p4", Label: "app-4", Target: "smith-app-4", Session: Session, Enabled: true},
		{ID: "p5", Label: "renamed", Target: "smith-app-5", Session: Session, Enabled: true},
		{ID: "p5b", Label: "app-5", Target: "smith-app-5", Session: Session, Enabled: true},
		{ID: "o1", Label: "other-1", Target: "smith-other-1", Session: Session, Enabled: false},
		{ID: "gone", Label: "old-1", Target: "smith-old-1", Session: Session, Enabled: false},
		{ID: "mine", Label: "workbox", Target: "workbox", Session: Session, Enabled: true},
	}
	got := Plan(sandboxes, profiles, recorded(profiles))
	want := []Action{
		{Kind: Remove, Label: "app-5", Target: "smith-app-5", ID: "p5b", Duplicate: true},
		{Kind: Remove, Label: "old-1", Target: "smith-old-1", ID: "gone"},
		{Kind: Disable, Label: "app-4", Target: "smith-app-4", ID: "p4"},
		{Kind: Enable, Label: "app-3", Target: "smith-app-3", ID: "p3"},
		{Kind: Add, Label: "app-1", Target: "smith-app-1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan:\n got %+v\nwant %+v", got, want)
	}
}

func TestPlanKeepsTheEnabledDuplicate(t *testing.T) {
	sandboxes := []Sandbox{{Name: "a", Target: "smith-a", Running: true}}
	profiles := []Profile{{ID: "old", Label: "a", Target: "smith-a", Session: Session}, {ID: "live", Label: "a", Target: "smith-a", Session: Session, Enabled: true}}
	want := []Action{{Kind: Remove, Label: "a", Target: "smith-a", ID: "old", Duplicate: true}}
	if got := Plan(sandboxes, profiles, recorded(profiles)); !reflect.DeepEqual(got, want) {
		t.Fatalf("plan = %+v, want %+v", got, want)
	}
}

func TestPlanTakesAnEmptySessionAsTheDefault(t *testing.T) {
	sandboxes := []Sandbox{{Name: "a", Target: "smith-a", Running: false}}
	profiles := []Profile{{ID: "1", Label: "a", Target: "smith-a", Enabled: true}}
	want := []Action{{Kind: Disable, Label: "a", Target: "smith-a", ID: "1"}}
	if got := Plan(sandboxes, profiles, recorded(profiles)); !reflect.DeepEqual(got, want) {
		t.Fatalf("plan = %+v, want %+v", got, want)
	}
}

func TestPlanLeavesForeignProfiles(t *testing.T) {
	profiles := []Profile{{ID: "a", Label: "workbox", Target: "workbox", Session: Session, Enabled: true},
		{ID: "b", Label: "x", Target: "ssh://me@smith-box:22", Session: Session, Enabled: true},
		// The operator's own machine for another session of a sandbox: not
		// Smith's, so neither a duplicate nor gone with the sandbox.
		{ID: "c", Label: "app/old", Target: "smith-app", Session: "old", Enabled: true}}
	if got := Plan([]Sandbox{{Name: "app", Target: "smith-app", Running: true}}, profiles, recorded(profiles)); len(got) != 1 || got[0].Kind != Add {
		t.Fatalf("foreign profiles changed: %+v", got)
	}
	// An empty record owns nothing, rather than everything.
	if got := Plan(nil, profiles, &Record{Profiles: map[string]RecordedProfile{}}); len(got) != 0 {
		t.Fatalf("empty record owned profiles: %+v", got)
	}
}

// The operator's own machine under a sandbox alias name (ADR-0028 D2,
// amendment of 2026-10-24): not in the record, so neither a duplicate of
// the sandbox's machine nor gone with a sandbox, and named as foreign.
func TestPlanLeavesAnUnrecordedAliasAlone(t *testing.T) {
	profiles := []Profile{
		{ID: "mine", Label: "my app box", Target: "smith-app", Session: Session, Enabled: true},
		{ID: "gone", Label: "my old box", Target: "smith-old", Session: Session, Enabled: true},
	}
	rec := &Record{Version: recordVersion, Profiles: map[string]RecordedProfile{}}
	rec.Add("s1", "smith-app", "app", time.Now())
	all := append([]Profile{{ID: "s1", Label: "app", Target: "smith-app", Session: Session, Enabled: true}}, profiles...)
	if got := Plan([]Sandbox{{Name: "app", Target: "smith-app", Running: true}}, all, rec); len(got) != 0 {
		t.Fatalf("the operator's machines were planned: %+v", got)
	}
	foreign := Foreign(all, "smith-", rec)
	if len(foreign) != 2 || foreign[0].ID != "mine" || foreign[1].ID != "gone" {
		t.Fatalf("foreign = %+v", foreign)
	}
}

func TestRecordAdoptsOnceAndRoundTrips(t *testing.T) {
	path := t.TempDir() + "/state/herdr-machines.json"
	rec, exists, err := LoadRecord(path)
	if err != nil || exists || len(rec.Profiles) != 0 {
		t.Fatalf("missing record = %+v %v %v", rec, exists, err)
	}
	profiles := []Profile{
		{ID: "s1", Label: "app", Target: "smith-app", Session: Session},
		{ID: "o1", Label: "app/old", Target: "smith-app", Session: "old"},
		{ID: "w1", Label: "workbox", Target: "workbox", Session: Session},
	}
	now := time.Date(2026, 10, 24, 22, 0, 0, 0, time.UTC)
	if adopted := rec.Adopt(profiles, "smith-", now); len(adopted) != 1 || adopted[0].ID != "s1" || !rec.Profiles["s1"].Adopted {
		t.Fatalf("adopted = %+v, record = %+v", adopted, rec.Profiles)
	}
	rec.Add("s2", "smith-two", "two", now)
	if err := rec.Save(path); err != nil {
		t.Fatal(err)
	}
	again, exists, err := LoadRecord(path)
	if err != nil || !exists || !reflect.DeepEqual(again, rec) {
		t.Fatalf("round trip = %+v %v %v, want %+v", again, exists, err, rec)
	}
	again.Remove("s1")
	if again.Has("s1") || !again.Has("s2") || Owned(Profile{ID: "s1"}, again) {
		t.Fatalf("remove = %+v", again.Profiles)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadRecord(path); err == nil {
		t.Fatal("a corrupt record was accepted")
	}
}

func TestPlanInStep(t *testing.T) {
	sandboxes := []Sandbox{{Name: "a", Target: "smith-a", Running: true}, {Name: "b", Target: "smith-b"}}
	profiles := []Profile{{ID: "1", Label: "a", Target: "smith-a", Session: Session, Enabled: true}, {ID: "2", Label: "b", Target: "smith-b", Session: Session}}
	if got := Plan(sandboxes, profiles, recorded(profiles)); len(got) != 0 {
		t.Fatalf("in-step catalog planned %+v", got)
	}
}

func TestAddAllowed(t *testing.T) {
	cases := []struct {
		local, sandbox string
		ok             bool
		reason         string
	}{
		{"0.9.5", "0.9.5", true, ""},
		{"0.9.6", "0.9.5", true, ""},
		{"0.9.5", "0.9.3", true, ""},
		{"0.9.5", "0.8.2", false, "0.9.0 or newer on both sides"},
		{"0.9.5", "", false, "not reported"},
		{"", "0.9.5", false, "did not report"},
	}
	for _, c := range cases {
		ok, reason := AddAllowed(c.local, c.sandbox)
		if ok != c.ok || !strings.Contains(reason, c.reason) {
			t.Errorf("AddAllowed(%q, %q) = %v %q", c.local, c.sandbox, ok, reason)
		}
	}
}

// listOutput is `herdr machine list --json` of Herdr 0.9.5, recorded in the
// spike of 2026-10-21 (docs/observations/herdr-machines-spike.md).
const listOutput = `[
  {
    "id": "e6ee41cabdee13224253c81aee6de74c",
    "label": "herdr-spike",
    "target": "smith-herdr-spike",
    "session": "default",
    "enabled": true,
    "selected": false
  }
]`

func TestCLI(t *testing.T) {
	var calls []string
	cli := CLI{Path: "/usr/bin/herdr", Run: func(_ context.Context, argv []string) ([]byte, error) {
		calls = append(calls, strings.Join(argv, " "))
		if argv[2] == "list" {
			return []byte(listOutput), nil
		}
		if argv[2] == "remove" && argv[3] == "missing" {
			return nil, errors.New("machine profile missing was not found")
		}
		return nil, nil
	}}
	list, err := cli.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Profile{{ID: "e6ee41cabdee13224253c81aee6de74c", Label: "herdr-spike", Target: "smith-herdr-spike", Session: "default", Enabled: true}}
	if !reflect.DeepEqual(list, want) {
		t.Fatalf("list = %+v", list)
	}
	for _, a := range []Action{
		{Kind: Add, Label: "app-1", Target: "smith-app-1"},
		{Kind: Enable, ID: "p1"},
		{Kind: Disable, ID: "p2"},
		{Kind: Remove, ID: "p3"},
	} {
		if err := cli.Apply(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}
	wantCalls := []string{
		"/usr/bin/herdr machine list --json",
		"/usr/bin/herdr machine add smith-app-1 --label app-1 --remote-session default",
		"/usr/bin/herdr machine enable p1",
		"/usr/bin/herdr machine disable p2",
		"/usr/bin/herdr machine remove p3",
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
	if err := cli.Apply(context.Background(), Action{Kind: Remove, ID: "missing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("failure not passed on: %v", err)
	}
	if err := cli.Apply(context.Background(), Action{Kind: Remove}); err == nil {
		t.Fatal("a removal without a profile id ran")
	}
}

func TestCLIListRejectsUnexpectedOutput(t *testing.T) {
	cli := CLI{Path: "herdr", Run: func(context.Context, []string) ([]byte, error) {
		return []byte("error: unrecognized subcommand 'machine'"), nil
	}}
	if _, err := cli.List(context.Background()); err == nil {
		t.Fatal("unexpected output accepted")
	}
}

// TestCLIRealProcess runs a stand-in herdr script, so the process path
// (null stdin, the error from stderr) is covered without Herdr.
func TestCLIRealProcess(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/herdr"
	body := "#!/bin/sh\n" +
		"if [ -t 0 ]; then echo 'stdin is a terminal' >&2; exit 3; fi\n" +
		"case \"$2\" in\n" +
		"list) echo '[]' ;;\n" +
		"remove) echo \"machine profile $3 was not found\" >&2; exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cli := CLI{Path: script}
	list, err := cli.List(context.Background())
	if err != nil || len(list) != 0 {
		t.Fatalf("list = %v, %v", list, err)
	}
	err = cli.Apply(context.Background(), Action{Kind: Remove, ID: "abc"})
	if err == nil || err.Error() != "machine profile abc was not found" {
		t.Fatalf("error = %v", err)
	}
	b, _ := json.Marshal(Action{Kind: Add, Label: "a", Target: "smith-a"})
	if string(b) != `{"action":"add","label":"a","target":"smith-a"}` {
		t.Fatalf("action JSON = %s", b)
	}
}

// TestCLITimeoutEndsTheWholeSession: a herdr whose child keeps the output
// pipes open (an ssh waiting for a passphrase) must not hold the caller past
// the time limit.
func TestCLITimeoutEndsTheWholeSession(t *testing.T) {
	script := t.TempDir() + "/herdr"
	body := "#!/bin/sh\nsleep 30 &\nsleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := CLI{Path: script}.run(context.Background(), 300*time.Millisecond, "machine", "list")
	if err == nil || !strings.Contains(err.Error(), "did not finish within") {
		t.Fatalf("error = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the call returned after %s; the child kept it waiting", d)
	}
}
