package client_test

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agentsetup"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/daemontest"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/rotation"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// open returns a session on the harness daemon that closes with the test.
func open(t *testing.T, h *daemontest.Harness) *client.Session {
	t.Helper()
	s, err := client.Open(context.Background(), client.Target{ConfigPath: h.ConfigPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// create makes a sandbox with the fake agent, the way `smith create` does.
func create(t *testing.T, s *client.Session, name string) {
	t.Helper()
	req := map[string]any{"name": name, "adapter": "fake"}
	if err := s.Scoped(name).Call(context.Background(), controlapi.MethodSandboxCreate, req, nil, nil, time.Minute); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
}

func TestReadsAgainstTheDaemon(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()

	ping, err := client.Ping(ctx, s)
	if err != nil || ping.Version == "" || ping.Role == "" {
		t.Fatalf("ping = %+v, %v", ping, err)
	}
	rows, err := client.ListSandboxes(ctx, s)
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty host: %v %v", rows, err)
	}
	create(t, s, "demo")
	rows, err = client.ListSandboxes(ctx, s)
	if err != nil || len(rows) != 1 {
		t.Fatalf("list = %v, %v", rows, err)
	}
	if r := rows[0]; r.Name != "demo" || r.ID == "" || r.Runtime != "STOPPED" || r.Adapter != "fake" || r.Backend == "" {
		t.Fatalf("row = %+v", r)
	}

	for _, checks := range []bool{false, true} {
		d, err := client.InspectSandbox(ctx, s, "demo", checks)
		if err != nil {
			t.Fatalf("inspect checks=%v: %v", checks, err)
		}
		if d.Sandbox.Name != "demo" || d.Sandbox.ImageRef != daemontest.Image || d.Agent == nil || d.Agent.Adapter != "fake" || len(d.Volumes) == 0 {
			t.Fatalf("details = %+v", d)
		}
	}
	if _, err := client.InspectSandbox(ctx, s, "nope", false); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("inspect of a missing sandbox = %v", err)
	}

	stats, err := client.Stats(ctx, s)
	if err != nil || len(stats) != 1 || stats[0].Name != "demo" || stats[0].Sampled {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	if _, err := client.Logs(ctx, s, "demo", 0); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("logs of a sandbox that never ran = %v", err)
	}
	if err := s.Call(ctx, controlapi.MethodSandboxStart, controlapi.StartParams{Name: "demo"}, nil, nil, time.Minute); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := client.Logs(ctx, s, "demo", 0); err != nil {
		t.Fatalf("logs: %v", err)
	}
	if rows, err = client.ListSandboxes(ctx, s); err != nil || rows[0].Runtime != "RUNNING" {
		t.Fatalf("list after start = %+v, %v", rows, err)
	}
	info, err := client.SystemInfo(ctx, s, 0)
	if err != nil || info.Backend == "" || info.Version == "" {
		t.Fatalf("system info = %+v, %v", info, err)
	}
	if st, err := client.ImageStatus(ctx, s, 0); err != nil || st.Ref == "" {
		t.Fatalf("image status = %+v, %v", st, err)
	}
	var usage []map[string]any
	if err := client.UsageInto(ctx, s, &usage); err != nil {
		t.Fatalf("usage: %v", err)
	}
}

// TestADaemonThatIsGoneIsAPrecondition pins what a front end shows when
// smithd is not there: an error it can tell from a refusal.
func TestADaemonThatIsGoneIsAPrecondition(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	h.Stop()
	_, err := client.ListSandboxes(context.Background(), s)
	if err == nil {
		t.Fatal("a stopped daemon answered")
	}
	if _, err := client.Open(context.Background(), client.Target{ConfigPath: h.ConfigPath}); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("open against a stopped daemon = %v", err)
	}
}

// TestViewsMatchDaemonTypes holds the client's view types to the daemon's
// result types: every field of a view exists on the daemon's type under the
// same JSON name with the same kind. A renamed or retyped field of the
// daemon then fails here, not silently in a window.
// TestUpgradeWordsMatchTheDaemon holds the statuses of an upgrade report
// the client names to the daemon's.
func TestUpgradeWordsMatchTheDaemon(t *testing.T) {
	if client.UpgradeOK != sandbox.UpgradeOK || client.UpgradeWarn != sandbox.UpgradeWarn || client.UpgradeFail != sandbox.UpgradeFail {
		t.Fatal("a check status differs from the daemon's")
	}
	if client.SwitchRunningAgent != sandbox.SwitchActionRunning || client.SwitchRebindOnly != sandbox.SwitchActionRebind || client.SwitchRebindStart != sandbox.SwitchActionStart || client.RotationProject != sandbox.RotationProject {
		t.Fatal("a switch action or the rotation setting differs from the daemon's")
	}
	if client.UpgradeStepDone != sandbox.StepDone || client.UpgradeStepSkipped != sandbox.StepSkipped || client.UpgradeStepFailed != sandbox.StepFailed {
		t.Fatal("a step status differs from the daemon's")
	}
}

// TestProjectWordsMatchTheDaemon holds the limit of a repository
// configuration and the rotation strategies the client names to the
// daemon's.
func TestProjectWordsMatchTheDaemon(t *testing.T) {
	if client.MaxRepoConfigBytes != project.MaxRepoConfigBytes {
		t.Fatal("the limit of a repository configuration differs from the daemon's")
	}
	for mine, daemons := range map[string][]string{
		client.RotationBest:         {rotation.StrategyBest, store.DefaultRotationStrategy},
		client.RotationConsumeFirst: {rotation.StrategyConsumeFirst},
	} {
		for _, theirs := range daemons {
			if mine != theirs {
				t.Fatalf("the rotation strategy %q differs from the daemon's %q", mine, theirs)
			}
		}
	}
}

func TestViewsMatchDaemonTypes(t *testing.T) {
	pairs := []struct{ view, daemon any }{
		{client.Sandbox{}, sandbox.Summary{}},
		{client.SandboxDetails{}, sandbox.SandboxInfo{}},
		{client.SandboxRecord{}, store.Sandbox{}},
		{client.SandboxRun{}, store.Run{}},
		{client.AgentBinding{}, store.AgentBinding{}},
		{client.AccessBinding{}, store.AccessBinding{}},
		{client.SandboxAuth{}, sandbox.AuthInfo{}},
		{client.SandboxSetup{}, sandbox.SetupInfo{}},
		{client.SandboxRotation{}, sandbox.RotationInfo{}},
		{client.SandboxRepo{}, store.SandboxRepo{}},
		{client.SandboxTask{}, sandbox.TaskInfo{}},
		{client.SandboxStats{}, sandbox.SandboxStats{}},
		{client.DestroyResult{}, sandbox.DestroyResult{}},
		{client.NewSandbox{}, sandbox.CreateRequest{}},
		{client.Project{}, project.GrantResult{}},
		{client.AuthProfile{}, auth.View{}},
		{client.AgentSetup{}, agentsetup.View{}},
		{client.SetupSecret{}, agentsetup.SecretState{}},
		{client.UpgradeReport{}, sandbox.UpgradeReport{}},
		{client.ProfileUsage{}, auth.UsageView{}},
		{client.SwitchResult{}, sandbox.SwitchResult{}},
		{client.SetupDetail{}, agentsetup.Detail{}},
		{client.SetupGrant{}, store.AgentSetupGrant{}},
		{client.SetupRemoval{}, agentsetup.RemoveResult{}},
		{client.AuthExplanation{}, auth.Explanation{}},
		{client.GCReport{}, sandbox.GCReport{}},
		{client.ReconcileReport{}, sandbox.ReconcileReport{}},
		{client.EgressLog{}, sandbox.EgressLog{}},
		{client.ProfileCheck{}, auth.CheckResult{}},
		{client.ImportPlan{}, sandbox.ImportPlan{}},
		{client.SandboxGit{}, gitident.Plan{}},
		{client.GitPerson{}, gitident.Identity{}},
		{client.SandboxHostIdentity{}, gitident.HostIdentity{}},
		{client.SandboxSigning{}, gitident.HostSigning{}},
	}
	for _, p := range pairs {
		matchView(t, reflect.TypeOf(p.view), reflect.TypeOf(p.daemon))
	}
}

// jsonFields maps the JSON names of a struct to its fields. The fields of
// an embedded struct without a name of its own are promoted, as
// encoding/json does. A tag option such as ",string" changes the JSON in a
// way this comparison does not model, so it is refused outright.
func jsonFields(t *testing.T, typ reflect.Type) map[string]reflect.StructField {
	t.Helper()
	out := map[string]reflect.StructField{}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if strings.Contains(opts, "string") {
			t.Errorf("%s.%s: the string option is not compared; extend matchView first", typ, f.Name)
			continue
		}
		if f.Anonymous && name == "" {
			embedded := f.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				for n, ef := range jsonFields(t, embedded) {
					if _, shadowed := out[n]; !shadowed {
						out[n] = ef
					}
				}
				continue
			}
		}
		if name == "" {
			name = f.Name
		}
		if name != "-" && f.IsExported() {
			out[name] = f
		}
	}
	return out
}

func matchView(t *testing.T, view, daemon reflect.Type) {
	t.Helper()
	want := jsonFields(t, daemon)
	for name, vf := range jsonFields(t, view) {
		df, ok := want[name]
		if !ok {
			t.Errorf("%s.%s: the daemon's %s has no JSON field %q", view, vf.Name, daemon, name)
			continue
		}
		matchKind(t, view.String()+"."+vf.Name, vf.Type, df.Type)
	}
}

func matchKind(t *testing.T, where string, view, daemon reflect.Type) {
	t.Helper()
	if view == daemon {
		return
	}
	if view.Kind() != daemon.Kind() {
		t.Errorf("%s: kind %s, the daemon has %s", where, view.Kind(), daemon.Kind())
		return
	}
	// Two different types of one kind have the same JSON only when neither
	// writes its own: a type with a marshaler is compared by identity.
	for _, typ := range []reflect.Type{view, daemon} {
		if typ.Implements(jsonMarshaler) || reflect.PointerTo(typ).Implements(jsonMarshaler) ||
			typ.Implements(textMarshaler) || reflect.PointerTo(typ).Implements(textMarshaler) {
			t.Errorf("%s: %s and the daemon's %s differ and one of them marshals itself", where, view, daemon)
			return
		}
	}
	switch view.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		matchKind(t, where, view.Elem(), daemon.Elem())
	case reflect.Map:
		matchKind(t, where+" (key)", view.Key(), daemon.Key())
		matchKind(t, where+" (value)", view.Elem(), daemon.Elem())
	case reflect.Struct:
		matchView(t, view, daemon)
	}
}

var (
	jsonMarshaler = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshaler = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
)

// TestAChangeAtAnotherRevisionIsRefusedByTheDaemon: the *At calls carry the
// policy revision they were decided on, and the daemon refuses them with
// CodeProjectChanged when another change landed since.
func TestAChangeAtAnotherRevisionIsRefusedByTheDaemon(t *testing.T) {
	if client.CodeProjectChanged != project.CodeProjectChanged || client.CodeProfileChanged != project.CodeProfileChanged {
		t.Fatal("the codes differ between the client and the daemon")
	}
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	if _, err := client.AddProfile(ctx, s, client.NewProfile{Alias: "gw", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}); err != nil {
		t.Fatal(err)
	}
	p, err := client.AddProject(ctx, s, controlapi.ProjectAddParams{Name: "storefront"})
	if err != nil {
		t.Fatal(err)
	}
	read := p.PolicyRevision
	if p, err = client.AllowProjectAuthAt(ctx, s, client.GrantExpect{Revision: read}, "storefront", "claude", "gw", false); err != nil || len(p.Grants) != 1 || p.PolicyRevision == read || len(p.Notes) == 0 {
		t.Fatalf("a grant at the revision read = %+v, %v", p, err)
	}
	for _, n := range p.Notes {
		if n == client.NoteUncheckedRevision {
			t.Fatal("this daemon knows the expectation")
		}
	}
	changed := func(err error) bool {
		var e *ops.Error
		return errors.As(err, &e) && e.Category == ops.CategoryConflict && e.Code == client.CodeProjectChanged
	}
	if _, err := client.RevokeProjectAuthAt(ctx, s, client.GrantExpect{Revision: read}, "storefront", "claude", "gw"); !changed(err) {
		t.Fatalf("a revoke decided before the grant = %v", err)
	}
	if _, err := client.ApplyProjectConfigAt(ctx, s, read, "storefront", "schema_version: 1\n"); !changed(err) {
		t.Fatalf("an approval decided before the grant = %v", err)
	}
	// The alias given to another profile since the read: refused with the
	// profile's code, whatever the project's revision.
	gw, err := client.InspectProfile(ctx, s, "gw")
	if err != nil {
		t.Fatal(err)
	}
	expect := client.GrantExpectOf(p, gw)
	if _, err := client.RenameProfile(ctx, s, "gw", "gw-old"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AddProfile(ctx, s, client.NewProfile{Alias: "gw", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-other-key",
		Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}); err != nil {
		t.Fatal(err)
	}
	profileChanged := func(err error) bool {
		var e *ops.Error
		return errors.As(err, &e) && e.Category == ops.CategoryConflict && e.Code == client.CodeProfileChanged
	}
	if _, err := client.AllowProjectAuthAt(ctx, s, client.GrantExpect{ProfileID: expect.ProfileID}, "storefront", "claude", "gw", false); !profileChanged(err) {
		t.Fatalf("a grant of an alias given to another profile = %v", err)
	}
	if _, err := client.AllowProjectAuthAt(ctx, s, client.GrantExpect{Revision: -1}, "storefront", "claude", "gw", false); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("a negative revision = %v", err)
	}
	if p, err = client.RevokeProjectAuthAt(ctx, s, client.GrantExpect{Revision: p.PolicyRevision, ProfileID: expect.ProfileID, ProfileRevision: expect.ProfileRevision}, "storefront", "claude", "gw-old"); err != nil || len(p.Grants) != 0 {
		t.Fatalf("a revoke at the revision and profile read = %+v, %v", p, err)
	}
}

// TestADefaultsChangeIsRefusedWhenTheProjectChanged: SetProjectAt carries
// the project as it was read, and the daemon refuses the change, writing
// nothing, when a default, the rotation or the grants changed since.
func TestADefaultsChangeIsRefusedWhenTheProjectChanged(t *testing.T) {
	h := daemontest.Start(t)
	s := open(t, h)
	ctx := context.Background()
	read, err := client.AddProject(ctx, s, controlapi.ProjectAddParams{Name: "storefront"})
	if err != nil {
		t.Fatal(err)
	}
	public := "public"
	set := controlapi.ProjectSetParams{Name: "storefront", Egress: &public}
	changed := func(err error) bool {
		var e *ops.Error
		return errors.As(err, &e) && e.Category == ops.CategoryConflict && e.Code == client.CodeProjectChanged
	}
	if _, err := client.AddProfile(ctx, s, client.NewProfile{Alias: "gw", Kind: "anthropic-gateway", BaseURL: "https://llm.company.example", Secret: "sk-test-key",
		Models: map[string]string{"primary": "a", "opus": "b", "sonnet": "c", "haiku": "d"}}); err != nil {
		t.Fatal(err)
	}
	model, on := "claude-opus-5", true
	for what, other := range map[string]func() error{
		"another default": func() error {
			_, err := client.SetProject(ctx, s, controlapi.ProjectSetParams{Name: "storefront", Model: &model})
			return err
		},
		"the rotation": func() error {
			_, err := client.SetProject(ctx, s, controlapi.ProjectSetParams{Name: "storefront", Rotation: &on})
			return err
		},
		"a grant": func() error {
			_, err := client.AllowProjectAuth(ctx, s, "storefront", "claude", "gw", false)
			return err
		},
	} {
		if err := other(); err != nil {
			t.Fatal(err)
		}
		if _, err := client.SetProjectAt(ctx, s, read, set); !changed(err) {
			t.Fatalf("a change decided before %s changed = %v", what, err)
		}
		now, err := client.ShowProject(ctx, s, "storefront")
		if err != nil || now.Defaults.Egress != "" {
			t.Fatalf("a refused change wrote %+v, %v", now, err)
		}
		read = now
	}
	out, err := client.SetProjectAt(ctx, s, read, set)
	if err != nil || out.Defaults.Egress != "public" {
		t.Fatalf("a change decided on the project as it is = %+v, %v", out, err)
	}
	for _, n := range out.Notes {
		if n == client.NoteUncheckedRevision {
			t.Fatal("this daemon knows the expectation")
		}
	}
}

// TestTheSettingsOfAProjectCoverEveryDefault: what project.set compares
// names every default a project has, so a default added later is part of
// the check.
func TestTheSettingsOfAProjectCoverEveryDefault(t *testing.T) {
	names := func(typ reflect.Type) map[string]bool {
		out := map[string]bool{}
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			out[name] = true
		}
		return out
	}
	settings := names(reflect.TypeOf(controlapi.ProjectSettings{}))
	for name := range names(reflect.TypeOf(store.ProjectDefaults{})) {
		if !settings[name] {
			t.Errorf("controlapi.ProjectSettings has no %s", name)
		}
	}
	for name := range names(reflect.TypeOf(client.ProjectDefaults{})) {
		if !settings[name] {
			t.Errorf("controlapi.ProjectSettings has no %s of the client's defaults", name)
		}
	}
}

// TestTheSettingsOfAProjectWithoutItsRotation: a project read without its
// rotation is expected to have the daemon's defaults, which a project that
// never set one has.
func TestTheSettingsOfAProjectWithoutItsRotation(t *testing.T) {
	got := client.SettingsOf(&client.Project{Defaults: client.ProjectDefaults{Egress: "public"}})
	if want := (controlapi.ProjectSettings{Egress: "public", AutoContinue: true, RotationStrategy: client.RotationBest}); got != want {
		t.Fatalf("the settings = %+v, want %+v", got, want)
	}
}

// The signing states a front end tells apart are the daemon's words.
func TestTheSigningStatesAreTheDaemons(t *testing.T) {
	for view, daemon := range map[string]string{
		client.SigningNone:      gitident.SigningNone,
		client.SigningSigned:    gitident.SigningSigned,
		client.SigningNotStaged: gitident.SigningNotStaged,
	} {
		if view != daemon {
			t.Errorf("signing state %q, the daemon says %q", view, daemon)
		}
	}
}
