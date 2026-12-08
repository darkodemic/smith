package services

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/client"
)

// The tests of this file need no daemon, so they run on every system the
// services build for.

// TestCleanRemovesWhatATerminalWouldInterpret covers DSK04 on the Go side.
func TestCleanRemovesWhatATerminalWouldInterpret(t *testing.T) {
	rows := []SandboxRow{{
		Name:    "esc-\x1b[31mred\x1b[0m-\x1b]0;title\x07end",
		Project: "<img src=x onerror=alert(1)>",
		Auth:    "a\u202eb\x00c",
		Usage:   &Usage{CPUPercent: 1},
	}}
	clean(&rows)
	if rows[0].Name != "esc-red-end" {
		t.Fatalf("escape sequences survive: %q", rows[0].Name)
	}
	// Markup is not an escape: it stays as it is and the window renders it
	// as text (the frontend's half of DSK04).
	if rows[0].Project != "<img src=x onerror=alert(1)>" {
		t.Fatalf("markup was changed: %q", rows[0].Project)
	}
	if rows[0].Auth != "abc" {
		t.Fatalf("control and bidi characters survive: %q", rows[0].Auth)
	}
	logs := SandboxLogs{Stdout: "line one\n\tline two\x1b[2J\nANTHROPIC_API_KEY=sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789"}
	clean(&logs)
	if !strings.HasPrefix(logs.Stdout, "line one\n\tline two\n") || strings.Contains(logs.Stdout, "sk-ant-api03") {
		t.Fatalf("log text = %q", logs.Stdout)
	}
	p := problemOf(&Error{Problem: Problem{Message: "x"}})
	if p == nil || p.Category != "internal" {
		t.Fatalf("problem of a foreign error = %+v", p)
	}
}

// TestCleanLeavesIdentifiersAlone: only free text is searched for secret
// shapes. A sandbox named like a key keeps its name, or its row would link
// to a sandbox that does not exist.
func TestCleanLeavesIdentifiersAlone(t *testing.T) {
	row := SandboxRow{Name: "sk-refactor-checkout-total", Project: "token=abcdef123456", Auth: "api-key-profile"}
	clean(&row)
	if row.Name != "sk-refactor-checkout-total" || row.Project != "token=abcdef123456" || row.Auth != "api-key-profile" {
		t.Fatalf("an identifier was redacted: %+v", row)
	}
	p := Problem{Message: "the gateway refused token=abcdef123456"}
	clean(&p)
	if strings.Contains(p.Message, "abcdef123456") {
		t.Fatalf("free text kept a secret shape: %q", p.Message)
	}
}

// TestCleanRefusesWhatItCannotReach: a value the walk cannot change must
// not pass through unseen.
func TestCleanRefusesWhatItCannotReach(t *testing.T) {
	for name, v := range map[string]any{
		"a value that is not a pointer": SandboxRow{Name: "x"},
		"a map":                         &struct{ M map[string]string }{M: map[string]string{"a": "b"}},
		"an interface":                  &struct{ V any }{V: "text"},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("clean accepted %s", name)
				}
			}()
			clean(v)
		}()
	}
}

// secretName matches a field that would carry a credential.
var secretName = regexp.MustCompile(`(?i)secret|token|passw|credential|private|api_?key|authorization`)

// windowTypes are the types the window can receive: what an exported
// method of a bound service returns, and what an event carries. What a
// method takes is not among them: a credential travels to the daemon as an
// input and never back.
// They are derived from the services themselves, so a new method is
// covered without anyone adding its type to a list.
func windowTypes(t *testing.T) []reflect.Type {
	t.Helper()
	types := []reflect.Type{reflect.TypeOf(FleetSnapshot{}), reflect.TypeOf(Progress{})}
	errType := reflect.TypeOf((*error)(nil)).Elem()
	for _, service := range []any{&Fleet{}, &Host{}, &Actions{}, &Projects{}, &Profiles{}, &Setups{}, &Access{}, &Remotes{}} {
		st := reflect.TypeOf(service)
		if st.NumMethod() == 0 {
			t.Fatalf("%s has no exported method", st)
		}
		for i := 0; i < st.NumMethod(); i++ {
			m := st.Method(i).Type
			for j := 0; j < m.NumOut(); j++ {
				if m.Out(j) != errType {
					types = append(types, m.Out(j))
				}
			}
		}
	}
	return types
}

// TestNoWindowTypeCarriesASecret is the structural half of "secrets are
// write-only" (ADR-0041 D6, plan P6): no type the window receives has a
// field named like a credential, and none has a shape the cleaning or this
// test cannot look into (a map, an interface, a struct of another
// package). A type that needs one must be discussed, not added.
func TestNoWindowTypeCarriesASecret(t *testing.T) {
	own := reflect.TypeOf(Target{}).PkgPath()
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			typ = typ.Elem()
		}
		switch typ.Kind() {
		case reflect.Map, reflect.Interface, reflect.Func, reflect.Chan:
			t.Errorf("%s is a %s, which the window types must not contain", path, typ.Kind())
			return
		case reflect.Struct:
		default:
			return
		}
		if typ == timeType || seen[typ] {
			return
		}
		if typ.PkgPath() != own {
			t.Errorf("%s is %s, a struct of another package: the window sees the types of this package only", path, typ)
			return
		}
		seen[typ] = true
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			// A flag or a count named after a credential says something
			// about one and cannot hold one.
			carries := f.Type.Kind() != reflect.Bool && f.Type.Kind() != reflect.Int && f.Type.Kind() != reflect.Int64
			if carries && (secretName.MatchString(f.Name) || secretName.MatchString(name)) {
				t.Errorf("%s.%s looks like a credential field", typ.Name(), f.Name)
			}
			walk(f.Type, typ.Name()+"."+f.Name)
		}
	}
	for _, typ := range windowTypes(t) {
		walk(typ, typ.String())
	}
	if len(seen) < 30 {
		t.Fatalf("only %d window types were found; is the derivation broken?", len(seen))
	}
}

// TestTheRevokeQuestionSaysWhatTheKeyIs: the question is worded by what
// the key reaches, because "no new connection to any sandbox" is false for
// an operator key, which reaches none and loses the control channel.
func TestTheRevokeQuestionSaysWhatTheKeyIs(t *testing.T) {
	text := func(q Confirmation) string { return q.Title + " | " + q.Message + " | " + q.Accept }
	q, err := revokeQuestion("this host", "laptop", ScopeAll, false)
	if s := text(q); err != nil || !strings.Contains(s, "stay open until they end") || strings.Contains(s, "other devices") {
		t.Fatalf("a revoke = %s, %v", s, err)
	}
	q, err = revokeQuestion("this host", "laptop", ScopeSandboxes, true)
	if s := text(q); err != nil || !strings.Contains(s, "those of other devices too") || !strings.Contains(s, "Revoke and disconnect") {
		t.Fatalf("a revoke with disconnect = %s, %v", s, err)
	}
	q, err = revokeQuestion("this host", "admin", ScopeOperator, false)
	if s := text(q); err != nil || !strings.Contains(s, "operator key") || !strings.Contains(s, "no longer run smith commands") || strings.Contains(s, "SSH connection to any sandbox") || strings.Contains(s, "this application loses") {
		t.Fatalf("a revoke of an operator key = %s, %v", s, err)
	}
	q, err = revokeQuestion("workstation devbox", "admin", ScopeOperator, false)
	if s := text(q); err != nil || !strings.Contains(s, "this application loses the workstation") {
		t.Fatalf("a revoke of an operator key over a remote = %s, %v", s, err)
	}
	if _, err := revokeQuestion("this host", "admin", ScopeOperator, true); err == nil {
		t.Fatal("an operator key was offered a disconnect, which closes nothing")
	}
}

// TestTheUseQuestionNamesWhereTheGatewayIs covers the wording of the move
// to a workstation: the account, the host, a port that is not the default,
// and whether anything recorded who answers there.
func TestTheUseQuestionNamesWhereTheGatewayIs(t *testing.T) {
	q := useQuestion("lab", "smith-operator", "10.0.4.20", 2222, true)
	if !strings.Contains(q.Message, "smith-operator@10.0.4.20 over SSH, port 2222") || strings.Contains(q.Message, "never synced") || q.Accept != "Use lab" {
		t.Fatalf("the question = %+v", q)
	}
	if q := useQuestion("devbox", "smith-operator", "devbox.example", 22, false); strings.Contains(q.Message, "port") || !strings.Contains(q.Message, "never synced") {
		t.Fatalf("the question for the default port, never synced = %+v", q)
	}
}

// TestEgressViewIsNewestFirst: the daemon returns the newest records
// oldest first; the window reads the newest one first, with times it can
// compare and a record whose time does not read shown as unknown.
func TestEgressViewIsNewestFirst(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	// The proxy writes two kinds of line: the decision about a request,
	// and the end of a connection it let through, which carries the bytes
	// and the duration and is not another request.
	log := &client.EgressLog{Sandbox: "app", Since: "2026-11-27T10:00:00Z", Matched: 4, Truncated: true, UnreadableFiles: []string{"audit.log.3"},
		Records: []client.EgressRecord{
			{Time: "2026-11-27T11:00:00Z", Event: client.EgressRequest, Host: "github.com", Port: 443, Decision: "allow"},
			{Time: "2026-11-27T11:00:04Z", Event: client.EgressClose, Host: "github.com", Port: 443, Decision: "allow", BytesIn: 10, BytesOut: 20, DurationMS: 4000},
			{Time: "2026-11-27T11:30:00.5Z", Event: client.EgressRequest, Host: "evil.example", Port: 443, Decision: "deny", Reason: "not_allowlisted"},
			{Time: "not a time", Event: client.EgressRequest, Host: "late.example", Decision: "allow"},
		},
		Destinations: []client.EgressDestination{
			{Host: "github.com", Port: 443, Allowed: 1, BytesIn: 10, BytesOut: 20, LastTime: "2026-11-27T11:00:04Z", LastDecision: "allow"},
			{Host: "evil.example", Port: 443, Denied: 1, LastTime: "2026-11-27T11:30:00.5Z", LastDecision: "deny", LastReason: "not_allowlisted"},
		},
	}
	v := egressView(log, now)
	if v.Sandbox != "app" || v.Matched != 4 || !v.Truncated || !v.At.Equal(now) || len(v.Records) != 4 || len(v.Destinations) != 2 {
		t.Fatalf("view = %+v", v)
	}
	if len(v.UnreadableFiles) != 1 || v.UnreadableFiles[0] != "audit.log.3" {
		t.Fatalf("unreadable files = %v", v.UnreadableFiles)
	}
	if v.Records[0].Host != "late.example" || !v.Records[0].At.IsZero() || v.Records[1].Reason != "not_allowlisted" || v.Records[3].Host != "github.com" || v.Records[3].At.Hour() != 11 {
		t.Fatalf("records = %+v", v.Records)
	}
	if end := v.Records[2]; end.Event != "close" || end.BytesIn != 10 || end.BytesOut != 20 || end.DurationMs != 4000 || v.Records[3].Event != "request" {
		t.Fatalf("the end of a connection = %+v, its request = %+v", end, v.Records[3])
	}
	// The host with the newest request is first, whatever order the daemon
	// returned them in.
	if v.Destinations[0].Host != "evil.example" || v.Destinations[0].LastReason != "not_allowlisted" || !v.Destinations[1].LastAt.Equal(time.Date(2026, 11, 27, 11, 0, 4, 0, time.UTC)) {
		t.Fatalf("destinations = %+v", v.Destinations)
	}
	// Nothing recorded is an empty list, not a missing one.
	if v := egressView(&client.EgressLog{Sandbox: "app"}, now); v.Records == nil || v.Destinations == nil || v.UnreadableFiles == nil {
		t.Fatalf("an empty record = %+v", v)
	}
}

// TestUsageViewSaysWhatEachProfileHas: a login with windows gets them, by
// smithd's own reading where there is one; a login that was not read, one
// that has to be made again and a profile that is no login say so instead;
// and what stopped at a limit is a note of its profile.
func TestUsageViewSaysWhatEachProfileHas(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	in := func(h int) *time.Time { t := now.Add(time.Duration(h) * time.Hour); return &t }
	v := usageView([]client.ProfileUsage{
		{Alias: "team-max", Kind: "claude-subscription", Credential: client.CredentialLogin, Login: &client.ProfileLogin{Email: "alice@example.com"},
			Usage: &client.LoginUsage{PollError: "HTTP 429", Windows: []client.UsageWindow{
				{Kind: client.WindowSession, Percent: 40, ResetsAt: in(2), Source: "usage", At: now.Add(-time.Hour)},
				{Kind: client.WindowSession, Percent: 55, ResetsAt: in(2), Source: "statusline", At: now.Add(-time.Minute)},
				{Kind: client.WindowWeeklyAll, Percent: 90, ResetsAt: in(100), Source: "usage", At: now.Add(-time.Hour)},
				{Kind: client.WindowWeeklyScoped, Label: "opus", Percent: 12, Source: "usage", At: now.Add(-time.Hour)},
			}},
			Limited:  []client.LimitedSandbox{{Sandbox: "app-1", Limit: &client.SandboxLimit{ResetsAt: in(3)}}, {Sandbox: "app-2", Limit: &client.SandboxLimit{}}},
			Rotation: []client.RotationWait{{Sandbox: "app-3", WaitingUntil: in(50), WaitingFor: "team-max-2"}, {Sandbox: "app-4", HaltedAt: in(-1), Continues: 3}}},
		{Alias: "fresh", Credential: client.CredentialLogin},
		{Alias: "gone", Credential: client.CredentialLogin, LoginState: client.LoginQuarantined},
		{Alias: "company", Kind: "anthropic-gateway"},
	}, now)
	if !v.At.Equal(now) || len(v.Rows) != 4 || v.Rows[0].Alias != "company" || v.Rows[3].Alias != "team-max" {
		t.Fatalf("rows = %+v", v.Rows)
	}
	if v.Rows[0].State != "no usage to read (anthropic-gateway)" || v.Rows[1].State != "not read yet" || !strings.Contains(v.Rows[2].State, "has to be made again") {
		t.Fatalf("states = %q, %q, %q", v.Rows[0].State, v.Rows[1].State, v.Rows[2].State)
	}
	for _, r := range v.Rows[:3] {
		if r.Windows == nil || len(r.Windows) != 0 || r.Notes == nil {
			t.Fatalf("a row without usage = %+v", r)
		}
	}
	// What the window lists is decided by a field, not by the words of a
	// state: the logins, whatever they say.
	if v.Rows[0].Login || !v.Rows[1].Login || !v.Rows[2].Login || !v.Rows[3].Login {
		t.Fatalf("logins = %v %v %v %v", v.Rows[0].Login, v.Rows[1].Login, v.Rows[2].Login, v.Rows[3].Login)
	}
	max := v.Rows[3]
	if max.State != "" || max.Account != "alice@example.com" || len(max.Windows) != 3 || max.Source != "statusline" || !max.SeenAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("the login = %+v", max)
	}
	// smithd's own reading of the session stands, not the newer report of
	// a sandbox; the week runs ahead of an even pace.
	if max.Windows[0].Name != "session (5h)" || max.Windows[0].Percent != 40 || max.Windows[0].AheadOfPace || max.Windows[1].Name != "week" || !max.Windows[1].AheadOfPace {
		t.Fatalf("windows = %+v", max.Windows)
	}
	// A window whose reset the provider did not give says so, and does
	// not carry a time that would read as one.
	if !max.Windows[0].ResetKnown || !max.Windows[0].ResetsAt.Equal(now.Add(2*time.Hour)) || max.Windows[2].ResetKnown || !max.Windows[2].ResetsAt.IsZero() {
		t.Fatalf("resets = %+v", max.Windows)
	}
	notes := strings.Join(max.Notes, " | ")
	for _, part := range []string{"app-1 stopped at a usage limit of team-max; it resets in 3h 0m", "app-2 stopped at a usage limit of team-max; the reset is not known yet",
		"app-3 waits for a reset", "team-max-2 is back in 2d 2h", "app-4: rotation stopped after 3 automatic continues", "the last usage read failed (HTTP 429)"} {
		if !strings.Contains(notes, part) {
			t.Fatalf("notes lack %q: %s", part, notes)
		}
	}
}

// TestSwitchPlanSaysWhatHappens: a switch of a running agent restarts it
// under the same conversation; any other applies at the next launch. The
// question of a switch is worded from the same plan and says which of the
// two it is, both accounts, and what the daemon warns about.
func TestSwitchPlanSaysWhatHappens(t *testing.T) {
	plan := client.SwitchPlan{Sandbox: "app", Agent: "claude", RuntimeState: "RUNNING", AgentState: "RUNNING", Action: client.SwitchRunningAgent,
		From: client.SwitchTarget{Alias: "team-max", Kind: "claude-subscription", Source: "project"}, To: client.SwitchTarget{Alias: "company", Kind: "anthropic-gateway", Gateway: "https://llm.company.example"},
		Warnings: []string{"the conversation so far will be sent to the target account or gateway on the next request (data boundary)"}}
	v := switchPlanView(plan)
	if !v.Restarts || v.From.Alias != "team-max" || v.To.Gateway != "https://llm.company.example" || len(v.Warnings) != 1 {
		t.Fatalf("view = %+v", v)
	}
	if got := switchDone("app", plan); got != "switched app to company; the same conversation continues" {
		t.Fatalf("done = %q", got)
	}
	q := switchQuestion("workstation devbox", plan)
	text := q.Title + " | " + q.Message + " | " + q.Accept
	for _, part := range []string{"Run the agent of app under company?", "On workstation devbox", "runs under team-max (claude-subscription) now",
		"The running agent is stopped and started again under company (anthropic-gateway through https://llm.company.example)", "continues the same conversation",
		"will be sent to the target account or gateway", "Switch the profile"} {
		if !strings.Contains(text, part) {
			t.Fatalf("the question lacks %q: %s", part, text)
		}
	}
	for _, action := range []string{client.SwitchRebindOnly, client.SwitchRebindStart, "an-action-of-a-newer-daemon"} {
		plan.Action = action
		if v := switchPlanView(plan); v.Restarts {
			t.Fatalf("%s reads as a restart of the running agent", action)
		}
		if got := switchDone("app", plan); got != "app uses company from its next launch" {
			t.Fatalf("%s: done = %q", action, got)
		}
		if q := switchQuestion("this host", plan); !strings.Contains(q.Message, "No agent runs now") || !strings.Contains(q.Message, "its next launch uses company") || strings.Contains(q.Message, "is stopped and started again") {
			t.Fatalf("%s: the question = %s", action, q.Message)
		}
	}
	// A sandbox that had no profile says so instead of leaving a gap.
	plan.From = client.SwitchTarget{}
	if q := switchQuestion("this host", plan); !strings.Contains(q.Message, "runs under no auth profile now") {
		t.Fatalf("the question without a profile = %s", q.Message)
	}
}
