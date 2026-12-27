package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/claudeoauth"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// fakeSwitch records the switches and resumes rotation asks for.
type fakeSwitch struct {
	calls   []sandbox.SwitchOptions
	resumed []sandbox.StartOptions
	err     error
}

func (f *fakeSwitch) AgentSwitch(_ context.Context, _ sandbox.OpContext, _ string, opts sandbox.SwitchOptions) (*sandbox.SwitchResult, error) {
	f.calls = append(f.calls, opts)
	return &sandbox.SwitchResult{Applied: f.err == nil}, f.err
}

func (f *fakeSwitch) AgentResume(_ context.Context, _ sandbox.OpContext, _ string, opts sandbox.StartOptions) (*sandbox.SandboxInfo, error) {
	f.resumed = append(f.resumed, opts)
	return &sandbox.SandboxInfo{}, nil
}

// rotationDaemon is eventDaemon with a second login, spare, both granted to
// a project with rotation on that the sandbox belongs to.
func rotationDaemon(t *testing.T) (*Daemon, *store.Store, *fakeSwitch, string, string) {
	t.Helper()
	ctx := context.Background()
	d, st, work := eventDaemon(t, 6*time.Hour)
	now := time.Now()
	doc, _ := (&claudeoauth.Credential{
		OAuth:   claudeoauth.OAuth{AccessToken: "s", RefreshToken: "rs", ExpiresAt: now.Add(6 * time.Hour).UnixMilli(), Scopes: []string{"user:inference"}},
		Account: json.RawMessage(`{"accountUuid":"acc-spare","organizationUuid":"org"}`),
	}).Marshal()
	login := d.auth.Login
	d.auth.Login = &oneProfile{countingAnthropic: &countingAnthropic{}, account: "acc-spare"}
	spare, err := d.auth.Add(ctx, auth.AddRequest{Alias: "spare", Kind: auth.TypeClaudeSubscription, Credential: auth.CredentialLogin, Secret: doc})
	if err != nil {
		t.Fatal(err)
	}
	d.auth.Login = login
	if err := st.CreateProject(ctx, &store.Project{ID: "pr", Name: "demo", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{work, spare.ID} {
		p, _ := st.GetAuthProfile(ctx, id)
		if err := st.PutProjectGrant(ctx, &store.ProjectGrant{ProjectID: "pr", Agent: "claude", ProfileID: id, ProfileRevision: p.MetadataRevision, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	sb, _ := st.GetSandbox(ctx, eventSandboxID)
	sb.ProjectID = "pr"
	if err := st.UpdateSandbox(ctx, sb); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAgentBinding(ctx, &store.AgentBinding{SandboxID: eventSandboxID, Adapter: "claude", DesiredAgentState: "RUNNING",
		ObservedAgentState: "RUNNING", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProjectRotation(ctx, &store.ProjectRotation{ProjectID: "pr", Enabled: true, AutoContinue: true, Strategy: "best", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	sw := &fakeSwitch{}
	d.switchAgents = sw
	return d, st, sw, work, spare.ID
}

func setUsage(t *testing.T, st *store.Store, profileID string, pct float64, resetIn time.Duration) {
	t.Helper()
	setUsageFrom(t, st, profileID, pct, resetIn, store.UsageFromPoll)
}

func setUsageFrom(t *testing.T, st *store.Store, profileID string, pct float64, resetIn time.Duration, source string) {
	t.Helper()
	now := time.Now()
	w := store.UsageWindow{Kind: claudeoauth.WindowSession, Percent: pct, Source: source, At: now}
	if resetIn != 0 {
		at := now.Add(resetIn)
		w.ResetsAt = &at
	}
	if err := st.PutClaudeUsage(context.Background(), &store.ClaudeUsage{ProfileID: profileID, Windows: []store.UsageWindow{w}, PolledAt: &now}); err != nil {
		t.Fatal(err)
	}
}

func TestRotationMovesAnAgentBetweenTurnsOffAFullAccount(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	h := d.eventsHandler()
	setUsage(t, st, work, 95, 2*time.Hour)
	setUsage(t, st, spare, 10, 0)
	// Mid-turn nothing moves.
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"UserPromptSubmit"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 0 {
		t.Fatalf("moved during a turn: %+v", sw.calls)
	}
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || sw.calls[0].Profile != "spare" || sw.calls[0].ContinuePrompt != "" {
		t.Fatalf("switches = %+v", sw.calls)
	}
	state, _ := st.GetSandboxRotation(ctx, eventSandboxID)
	if state == nil || state.FromProfile != work || state.ToProfile != spare || state.Trigger != "proactive" || state.LeftHeadroom == nil || *state.LeftHeadroom != 5 {
		t.Fatalf("state = %+v", state)
	}
	// A profile turned out of rotation is no target, and rotation off
	// moves nothing.
	if err := st.SetLoginRotation(ctx, spare, false); err != nil {
		t.Fatal(err)
	}
	state.MovedAt = nil
	_ = st.PutSandboxRotation(ctx, state)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 {
		t.Fatalf("moved onto a profile out of rotation: %+v", sw.calls)
	}
}

func TestALimitIsContinuedThreeTimesAtMost(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	h := d.eventsHandler()
	setUsage(t, st, work, 60, 2*time.Hour)
	setUsage(t, st, spare, 10, 0)
	for i := 1; i <= continueLimit; i++ {
		if code := post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`); code != http.StatusNoContent {
			t.Fatalf("hook: %d", code)
		}
		// Rounds a few minutes apart: limit-forced moves keep a gap.
		d.rotate(ctx, time.Now().Add(time.Duration(i)*3*time.Minute))
		if len(sw.calls) != i || sw.calls[i-1].Profile != "spare" || sw.calls[i-1].ContinuePrompt != continuePrompt {
			t.Fatalf("continue %d: %+v", i, sw.calls)
		}
		if lims, _ := st.SandboxLimits(ctx); len(lims) != 0 {
			t.Fatalf("the limit of the account left stayed: %+v", lims)
		}
	}
	// A fourth limit before any turn succeeded halts rotation.
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	d.rotate(ctx, time.Now().Add(20*time.Minute))
	state, _ := st.GetSandboxRotation(ctx, eventSandboxID)
	if len(sw.calls) != continueLimit || state.HaltedAt == nil || state.Continues != continueLimit {
		t.Fatalf("after the fourth limit: %d switches, state %+v", len(sw.calls), state)
	}
	// A turn that ends normally starts the count again.
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	if state, _ = st.GetSandboxRotation(ctx, eventSandboxID); state.HaltedAt != nil || state.Continues != 0 {
		t.Fatalf("after a normal turn: %+v", state)
	}
}

func TestWithEveryAccountFullTheAgentWaitsThenContinuesWhereItIs(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	h := d.eventsHandler()
	setUsage(t, st, work, 100, 2*time.Hour)
	setUsage(t, st, spare, 100, 3*time.Hour)
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	d.rotate(ctx, time.Now())
	state, _ := st.GetSandboxRotation(ctx, eventSandboxID)
	if len(sw.calls) != 0 || state == nil || state.WaitingUntil == nil || state.WaitingFor != work {
		t.Fatalf("waiting: %+v %+v", sw.calls, state)
	}
	// The window reset and smithd saw the usage after the limit: continue
	// on the same account.
	time.Sleep(10 * time.Millisecond)
	setUsage(t, st, work, 0, 5*time.Hour)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || sw.calls[0].Profile != "work" || sw.calls[0].ContinuePrompt != continuePrompt {
		t.Fatalf("continue in place: %+v", sw.calls)
	}
	if state, _ = st.GetSandboxRotation(ctx, eventSandboxID); state.WaitingUntil != nil || state.Continues != 1 || state.ToProfile != "" {
		t.Fatalf("after continuing in place: %+v", state)
	}
}

// The automatic "continue" is for the turn the limit interrupted. After a
// /clear there is none in the conversation the agent is in: the agent still
// moves off a full account, but gets no prompt and is not restarted for
// one. A /resume back into the interrupted conversation has the turn again.
// The limit of a background session says nothing about the agent's turn.
func TestALimitIsNotContinuedInAnotherConversation(t *testing.T) {
	const interrupted, other = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	hook := func(event, conversation string, pid int) string {
		return fmt.Sprintf(`{"hook_event_name":%q,"error":"rate_limit","session_id":%q,"agent_pid":%d}`, event, conversation, pid)
	}
	limited := hook("StopFailure", interrupted, 41)
	for _, tc := range []struct {
		name      string
		hooks     []string
		continued bool
	}{
		{"stays", []string{limited}, true},
		{"cleared", []string{limited, hook("SessionStart", other, 41)}, false},
		{"back again", []string{limited, hook("SessionStart", other, 41), hook("SessionStart", interrupted, 41)}, true},
		{"a background session starts", []string{limited, hook("SessionStart", other, 42)}, true},
		{"a background session hits it too", []string{limited, hook("StopFailure", other, 42)}, true},
		{"only a background session hits it", []string{hook("Stop", interrupted, 41), hook("StopFailure", other, 42)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d, st, sw, work, spare := rotationDaemon(t)
			svc, err := sandbox.New(sandbox.Options{Store: st, Backend: fake.New(), Config: config.Default(),
				Adapters: map[string]agent.Adapter{"fake": fakeagent.New()}, Logger: d.logger})
			if err != nil {
				t.Fatal(err)
			}
			d.service = svc
			b, err := st.GetAgentBinding(ctx, eventSandboxID)
			if err != nil {
				t.Fatal(err)
			}
			b.NativeSessionID, b.LaunchConfig = interrupted, json.RawMessage(`{"handle":{"name":"primary","pid":41}}`)
			if err := st.UpsertAgentBinding(ctx, b); err != nil {
				t.Fatal(err)
			}
			h := d.eventsHandler()
			setUsage(t, st, work, 100, 2*time.Hour)
			setUsage(t, st, spare, 100, 3*time.Hour)
			for _, body := range tc.hooks {
				post(t, h, "/v1/hook", eventSandboxID, body)
			}
			// The account has room again: only a turn to continue is a
			// reason to restart the agent on it.
			time.Sleep(10 * time.Millisecond)
			setUsage(t, st, work, 0, 5*time.Hour)
			d.rotate(ctx, time.Now())
			if tc.continued {
				if len(sw.calls) != 1 || sw.calls[0].ContinuePrompt != continuePrompt || sw.calls[0].ContinueConversation != interrupted {
					t.Fatalf("in place: %+v", sw.calls)
				}
				return
			}
			if len(sw.calls) != 0 {
				t.Fatalf("restarted without a turn to continue: %+v", sw.calls)
			}
			// Full again, with room elsewhere: it moves, without a prompt.
			setUsage(t, st, work, 100, 2*time.Hour)
			setUsage(t, st, spare, 10, 0)
			d.rotate(ctx, time.Now())
			if len(sw.calls) != 1 || sw.calls[0].Profile != "spare" || sw.calls[0].ContinuePrompt != "" {
				t.Fatalf("moved: %+v", sw.calls)
			}
		})
	}
}

// A limit belongs to the turn that hit it: an agent started after it, or a
// prompt sent since, is not an interrupted turn, and a move would stop a
// turn in flight.
func TestALimitCountsOnlyForTheTurnItInterrupted(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	h := d.eventsHandler()
	setUsage(t, st, work, 60, time.Hour)
	setUsage(t, st, spare, 10, 0)
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	// The operator typed a prompt since: the agent is mid-turn.
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"UserPromptSubmit"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 0 {
		t.Fatalf("moved during the operator's turn: %+v", sw.calls)
	}
	// A limit older than the running agent is someone else's.
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	e, _ := st.LatestAgentExecution(ctx, eventSandboxID)
	later := time.Now().Add(time.Second)
	e.StartedAt = &later
	_ = st.UpdateAgentExecution(ctx, e)
	d.rotate(ctx, time.Now().Add(2*time.Second))
	if len(sw.calls) != 0 {
		t.Fatalf("a limit and an event older than the agent moved it: %+v", sw.calls)
	}
}

// A statusline can say a login is full, but only smithd's own reading or
// the agent's own limit forces a move past the cooldown.
func TestAStatuslineAloneDoesNotForceAMove(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	post(t, d.eventsHandler(), "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	setUsage(t, st, spare, 10, 0)
	recent := time.Now().Add(-time.Minute)
	_ = st.PutSandboxRotation(ctx, &store.SandboxRotation{SandboxID: eventSandboxID, FromProfile: spare, ToProfile: work, MovedAt: &recent, Trigger: "proactive", UpdatedAt: recent})
	setUsageFrom(t, st, work, 100, time.Hour, store.UsageFromStatusline)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 0 {
		t.Fatalf("a statusline forced a move inside the cooldown: %+v", sw.calls)
	}
	setUsage(t, st, work, 100, time.Hour)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || sw.calls[0].Profile != "spare" {
		t.Fatalf("smithd's own reading of a full login: %+v", sw.calls)
	}
	// Review finding G5: the binding rotation leaves is its own, soft one.
	if !sw.calls[0].ByRotation {
		t.Fatalf("a rotation move must mark its switch: %+v", sw.calls[0])
	}
}

// A move that stopped the agent and failed on the target starts it again
// where it was, records why, and leaves the sandbox alone for a while.
func TestAFailedMoveStartsTheAgentAgainAndBacksOff(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	sw.err = ops.New(ops.CategoryBackend, "the target did not start").WithCode(auth.CodeSwitchFailed)
	setUsage(t, st, work, 95, time.Hour)
	setUsage(t, st, spare, 10, 0)
	post(t, d.eventsHandler(), "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || len(sw.resumed) != 1 || sw.resumed[0].AuthProfile != "work" {
		t.Fatalf("switch %+v resume %+v", sw.calls, sw.resumed)
	}
	state, _ := st.GetSandboxRotation(ctx, eventSandboxID)
	if state == nil || state.FailedAt == nil || state.LastError == "" || state.ToProfile != "" {
		t.Fatalf("state = %+v", state)
	}
	d.rotate(ctx, time.Now().Add(time.Minute))
	if len(sw.calls) != 1 {
		t.Fatalf("retried inside the backoff: %+v", sw.calls)
	}
	sw.err = nil
	d.rotate(ctx, time.Now().Add(moveFailBackoff+time.Minute))
	if state, _ = st.GetSandboxRotation(ctx, eventSandboxID); len(sw.calls) != 2 || state.LastError != "" || state.FailedAt != nil {
		t.Fatalf("after the backoff: %+v, state %+v", sw.calls, state)
	}
}

// An agent on a login turned out of rotation still moves off it when it
// fills; nothing moves onto it.
func TestAnAgentLeavesALoginOutOfRotation(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	_ = st.SetLoginRotation(ctx, work, false)
	setUsage(t, st, work, 95, time.Hour)
	setUsage(t, st, spare, 10, 0)
	post(t, d.eventsHandler(), "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || sw.calls[0].Profile != "spare" {
		t.Fatalf("off a login out of rotation: %+v", sw.calls)
	}
}

func TestAProjectWithoutRotationIsLeftAlone(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	_ = st.PutProjectRotation(ctx, &store.ProjectRotation{ProjectID: "pr", Enabled: false, AutoContinue: true, Strategy: "best", UpdatedAt: time.Now()})
	setUsage(t, st, work, 100, time.Hour)
	setUsage(t, st, spare, 10, 0)
	post(t, d.eventsHandler(), "/v1/hook", eventSandboxID, `{"hook_event_name":"StopFailure","error":"rate_limit"}`)
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 0 {
		t.Fatalf("rotation off moved the agent: %+v", sw.calls)
	}
}

func TestASandboxsOwnSettingWinsOverTheProjects(t *testing.T) {
	ctx := context.Background()
	d, st, sw, work, spare := rotationDaemon(t)
	h := d.eventsHandler()
	setUsage(t, st, work, 95, time.Hour)
	setUsage(t, st, spare, 10, 0)
	post(t, h, "/v1/hook", eventSandboxID, `{"hook_event_name":"Stop"}`)
	// The project rotates; the sandbox says off.
	_ = st.PutSandboxRotation(ctx, &store.SandboxRotation{SandboxID: eventSandboxID, Setting: store.RotationOff, UpdatedAt: time.Now()})
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 0 {
		t.Fatalf("moved a sandbox set off: %+v", sw.calls)
	}
	// The project does not; the sandbox says on.
	_ = st.PutProjectRotation(ctx, &store.ProjectRotation{ProjectID: "pr", Enabled: false, AutoContinue: true, Strategy: "best", UpdatedAt: time.Now()})
	_ = st.PutSandboxRotation(ctx, &store.SandboxRotation{SandboxID: eventSandboxID, Setting: store.RotationOn, UpdatedAt: time.Now()})
	d.rotate(ctx, time.Now())
	if len(sw.calls) != 1 || sw.calls[0].Profile != "spare" {
		t.Fatalf("a sandbox set on in a project without rotation: %+v", sw.calls)
	}
	if state, _ := st.GetSandboxRotation(ctx, eventSandboxID); state.Setting != store.RotationOn {
		t.Fatalf("the move dropped the sandbox's setting: %+v", state)
	}
}
