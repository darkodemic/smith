package sandbox

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// reportHarness is a harness with a running agent whose conversation has
// saved state, and the PID its hooks report.
func reportHarness(t *testing.T) (*harness, *SandboxInfo, int) {
	t.Helper()
	h := newHarness(t)
	h.svc.followWaits = []time.Duration{0, 5 * time.Millisecond, 20 * time.Millisecond}
	h.create("demo")
	info := h.start("demo", false)
	handle, ok := h.svc.handle(info.Agent)
	if !ok || handle.PID == 0 {
		t.Fatalf("the harness gave the agent no pid: %+v", info.Agent)
	}
	return h, info, handle.PID
}

// saveConversation gives another conversation the saved state of the
// recorded one, as the agent does after a /clear.
func saveConversation(t *testing.T, h *harness, info *SandboxInfo) string {
	t.Helper()
	id := uuid.NewString()
	files := h.homeFiles(info)
	dir := "/home/dev/.smith-fake-agent/"
	for _, name := range []string{"/meta.json", "/transcript.jsonl"} {
		content, ok := files[dir+info.Agent.NativeSessionID+name]
		if !ok {
			t.Fatalf("fixture has no %s", name)
		}
		files[dir+id+name] = content
	}
	return id
}

// hear hands a report over and settles it before it returns, where
// ReportConversation leaves that to the background.
func (h *harness) hear(sandboxID string, r ConversationReport) {
	if _, follow := h.svc.noteReport(h.ctx, sandboxID, r); follow {
		h.svc.followReports(h.ctx, sandboxID)
	}
}

// note leaves a report pending, as when its state could not be looked for
// yet.
func (h *harness) note(sandboxID, id string, pid int) reportedConversation {
	h.t.Helper()
	if _, follow := h.svc.noteReport(h.ctx, sandboxID, ConversationReport{ID: id, PID: pid}); !follow {
		h.t.Fatal("the report was not noted")
	}
	h.svc.reportMu.Lock()
	defer h.svc.reportMu.Unlock()
	h.svc.reports[sandboxID].following = false
	return *h.svc.reports[sandboxID].pending
}

func (h *harness) report(sandboxID, id string, pid int) {
	h.hear(sandboxID, ConversationReport{ID: id, PID: pid})
}

func resumedConversation(t *testing.T, b *store.AgentBinding) string {
	t.Helper()
	argv := strings.Fields(launchArgv(t, b))
	if !hasFlag(argv, "--resume") {
		t.Fatalf("the agent was not resumed: %v", argv)
	}
	return flagValue(argv, "--session-id")
}

// After a /clear the next start continues the conversation the agent was
// in, not the one the sandbox began with.
func TestTheNextStartContinuesTheConversationTheAgentMovedTo(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	h.svc.ReportConversation(h.ctx, info.Sandbox.ID, ConversationReport{ID: id, PID: pid})
	deadline := time.Now().Add(5 * time.Second)
	for h.binding(t).NativeSessionID != id {
		if time.Now().After(deadline) {
			t.Fatalf("the report was not recorded: %+v", h.binding(t))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if b := h.binding(t); b.NativeSource != conversationReported || !b.ConversationSeen {
		t.Fatalf("binding = %+v", b)
	}
	h.stop("demo")
	if got := resumedConversation(t, h.start("demo", false).Agent); got != id {
		t.Fatalf("resumed %s, want %s", got, id)
	}
}

// A background session of the agent inherits the hooks and has another
// PID; its conversation is its own. Malformed reports are dropped too.
func TestOnlyTheLaunchedAgentMovesTheConversation(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	h.report(info.Sandbox.ID, id, pid+1)
	h.report(info.Sandbox.ID, id, 0)
	h.report(info.Sandbox.ID, "../../etc/passwd", pid)
	h.report(info.Sandbox.ID, "", pid)
	h.report("99999999-9999-4999-8999-999999999999", id, pid)
	if got := h.stop("demo").Agent.NativeSessionID; got != info.Agent.NativeSessionID {
		t.Fatalf("conversation = %s, want %s", got, info.Agent.NativeSessionID)
	}
}

// Smith never records a conversation it could not resume. A report whose
// state shows up only later is settled at the agent's stop.
func TestAReportWaitsForTheSavedState(t *testing.T) {
	h, info, pid := reportHarness(t)
	lost := uuid.NewString()
	h.report(info.Sandbox.ID, lost, pid)
	if got := h.stop("demo").Agent.NativeSessionID; got != info.Agent.NativeSessionID {
		t.Fatalf("a conversation without state was recorded: %s", got)
	}
	again := h.start("demo", false)
	handle, _ := h.svc.handle(again.Agent)
	id := saveConversation(t, h, info)
	h.note(info.Sandbox.ID, id, handle.PID)
	if got := h.stop("demo").Agent; got.NativeSessionID != id || got.NativeSource != conversationReported {
		t.Fatalf("the stop did not settle the report: %+v", got)
	}
}

// A return to the recorded conversation, with /resume, voids an earlier
// report, and a report of an earlier process says nothing about a later
// one.
func TestAReportEndsWithTheReturnAndWithTheProcess(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	r := h.note(info.Sandbox.ID, id, pid)
	h.report(info.Sandbox.ID, info.Agent.NativeSessionID, pid)
	h.svc.adoptReport(h.ctx, info.Sandbox.ID, r)
	if got := h.stop("demo").Agent.NativeSessionID; got != info.Agent.NativeSessionID {
		t.Fatalf("a void report was recorded: %s", got)
	}
	h.start("demo", false)
	h.report(info.Sandbox.ID, id, pid)
	if got := h.stop("demo").Agent.NativeSessionID; got != info.Agent.NativeSessionID {
		t.Fatalf("a report of the process before was recorded: %s", got)
	}
}

// While an operation holds the sandbox the report waits for it.
func TestAReportWaitsForARunningOperation(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	unlock, err := h.svc.lock(h.ctx, info.Sandbox.ID, "op")
	if err != nil {
		t.Fatal(err)
	}
	r := h.note(info.Sandbox.ID, id, pid)
	h.svc.adoptReport(h.ctx, info.Sandbox.ID, r)
	if h.binding(t).NativeSessionID == id || !h.svc.isPending(info.Sandbox.ID, r) {
		t.Fatal("the report was settled under a running operation")
	}
	unlock()
	h.svc.adoptReport(h.ctx, info.Sandbox.ID, r)
	if h.binding(t).NativeSessionID != id || h.svc.isPending(info.Sandbox.ID, r) {
		t.Fatal("the report was not settled after the operation")
	}
}

// The write of a report holds the sandbox for a moment; an operation that
// comes right then waits for it instead of failing, which would keep the
// rotation away for ten minutes.
func TestAnOperationOutwaitsTheWriteOfAReport(t *testing.T) {
	h, info, _ := reportHarness(t)
	v, _ := h.svc.locks.LoadOrStore(info.Sandbox.ID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	go func() {
		time.Sleep(20 * time.Millisecond)
		mu.Unlock()
	}()
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
}

// However much a sandbox reports, one goroutine looks for its state, and
// reports that change all the time get one look per pause.
func TestManyReportsHaveOneFollower(t *testing.T) {
	h, info, pid := reportHarness(t)
	h.svc.followWaits = []time.Duration{0, 10 * time.Millisecond, 50 * time.Millisecond, 50 * time.Millisecond}
	before := h.execCount("validate")
	followers := 0
	done := make(chan struct{})
	for start := time.Now(); time.Since(start) < 300*time.Millisecond; {
		if _, follow := h.svc.noteReport(h.ctx, info.Sandbox.ID, ConversationReport{ID: uuid.NewString(), PID: pid}); follow {
			followers++
			go func() {
				h.svc.followReports(h.ctx, info.Sandbox.ID)
				close(done)
			}()
		}
	}
	if followers != 1 {
		t.Fatalf("followers = %d", followers)
	}
	<-done
	if looks := h.execCount("validate") - before; looks > 12 {
		t.Fatalf("looks = %d", looks)
	}
	// The next report is followed again.
	id := saveConversation(t, h, info)
	h.report(info.Sandbox.ID, id, pid)
	if got := h.binding(t).NativeSessionID; got != id {
		t.Fatalf("conversation = %s, want %s", got, id)
	}
}

// Hooks post in the background and may overtake one another: the end of a
// turn in the old conversation that arrives after the /clear changes
// nothing. A clock that was set back does not silence the agent.
func TestALateReportDoesNotUndoANewerOne(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	at := time.Now()
	h.hear(info.Sandbox.ID, ConversationReport{ID: id, PID: pid, At: at})
	h.hear(info.Sandbox.ID, ConversationReport{ID: info.Agent.NativeSessionID, PID: pid, At: at.Add(-time.Second)})
	if got := h.binding(t).NativeSessionID; got != id {
		t.Fatalf("a late report moved the conversation back to %s", got)
	}
	h.hear(info.Sandbox.ID, ConversationReport{ID: info.Agent.NativeSessionID, PID: pid, At: at.Add(-time.Hour)})
	if got := h.binding(t).NativeSessionID; got != info.Agent.NativeSessionID {
		t.Fatalf("conversation = %s after the clock was set back", got)
	}
}

// An agent that ended by itself was never stopped; its last report is
// settled by the stop of the sandbox, or by the launch that brings the
// agent back.
func TestAReportOfAnAgentThatEndedByItselfIsSettled(t *testing.T) {
	for _, how := range []string{"sandbox stop", "agent resume"} {
		h, info, pid := reportHarness(t)
		id := saveConversation(t, h, info)
		h.note(info.Sandbox.ID, id, pid)
		h.procOf(h.runtimeOf(t, info)).running = false
		if _, err := h.svc.Reconcile(h.ctx); err != nil {
			t.Fatal(err)
		}
		if b := h.binding(t); b.ObservedAgentState != string(AgentStopped) || b.NativeSessionID == id {
			t.Fatalf("fixture: %+v", b)
		}
		var resumed *SandboxInfo
		if how == "sandbox stop" {
			if got := h.stop("demo").Agent.NativeSessionID; got != id {
				t.Fatalf("%s: conversation = %s, want %s", how, got, id)
			}
			resumed = h.start("demo", false)
		} else {
			var err error
			if resumed, err = h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		if got := resumedConversation(t, resumed.Agent); got != id {
			t.Fatalf("%s: resumed %s, want %s", how, got, id)
		}
	}
}

// A conversation without an answer has no model to continue on, so its
// resume is asked to pass the start model; one with an answer keeps its own.
func TestAConversationWithoutAnAnswerResumesOnTheStartModel(t *testing.T) {
	h := newHarness(t)
	ad := &checkedFake{Adapter: fakeagent.New()}
	h.svc.adapters["fake"] = ad
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fake", Model: "claude-opus-5-5"}); err != nil {
		t.Fatal(err)
	}
	h.start("demo", false)
	for _, tc := range []struct {
		answered bool
		err      error
		want     bool
	}{{answered: false, want: true}, {answered: true, want: false}, {err: ops.New(ops.CategoryBackend, "exec failed"), want: false}} {
		ad.answered, ad.answerErr, ad.resumes = tc.answered, tc.err, nil
		h.stop("demo")
		h.start("demo", false)
		if len(ad.resumes) != 1 || ad.resumes[0] != tc.want {
			t.Fatalf("%+v: unanswered = %v", tc, ad.resumes)
		}
	}
}

// A check that fails at the agent's stop says nothing about the state: the
// report stays, and the next launch settles it.
func TestAFailedCheckKeepsTheReport(t *testing.T) {
	h, info, pid := reportHarness(t)
	ad := &checkedFake{Adapter: fakeagent.New()}
	h.svc.adapters["fake"] = ad
	id := saveConversation(t, h, info)
	h.note(info.Sandbox.ID, id, pid)
	ad.stateErr = ops.New(ops.CategoryBackend, "exec timed out")
	stopped, err := h.svc.AgentStop(h.ctx, h.oc(), "demo")
	if err != nil || stopped.Agent.NativeSessionID == id {
		t.Fatalf("stop = %+v %v", stopped, err)
	}
	ad.stateErr = nil
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resumedConversation(t, resumed.Agent); got != id {
		t.Fatalf("resumed %s, want %s", got, id)
	}
}

// A new conversation that got no message is started again, also in a
// sandbox whose earlier conversation had saved state (finding #93).
func TestANewConversationWithoutAMessageStartsAgain(t *testing.T) {
	h, info, pid := reportHarness(t)
	h.report(info.Sandbox.ID, saveConversation(t, h, info), pid)
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	fresh, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true})
	if err != nil {
		t.Fatal(err)
	}
	files := h.homeFiles(info)
	for name := range files {
		if strings.Contains(name, fresh.Agent.NativeSessionID) {
			delete(files, name)
		}
	}
	h.stop("demo")
	again := h.start("demo", false)
	if argv := strings.Fields(launchArgv(t, again.Agent)); hasFlag(argv, "--resume") || again.Agent.NativeSessionID != fresh.Agent.NativeSessionID {
		t.Fatalf("argv = %v", argv)
	}
}

// A launch that fails early leaves the binding without a conversation and
// with the handle of the agent that ended; what that agent last reported
// must not come back as the conversation the operator gave up.
func TestAReportDoesNotUndoANewConversationWhoseLaunchFailed(t *testing.T) {
	h, info, pid := reportHarness(t)
	ad := &checkedFake{Adapter: fakeagent.New()}
	h.svc.adapters["fake"] = ad
	r := h.note(info.Sandbox.ID, saveConversation(t, h, info), pid)
	h.procOf(h.runtimeOf(t, info)).running = false
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	ad.probeErr = ops.New(ops.CategoryBackend, "probe failed")
	if _, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true}); err == nil {
		t.Fatal("fixture: the launch must fail")
	}
	h.svc.adoptReport(h.ctx, info.Sandbox.ID, r)
	if b := h.binding(t); b.NativeSessionID != "" {
		t.Fatalf("the abandoned conversation came back: %+v", b)
	}
}

// checkedFake is the fake agent with answers and failures a test sets, and
// a record of what each resume was told about its conversation.
type checkedFake struct {
	*fakeagent.Adapter
	answered  bool
	answerErr error
	stateErr  error
	probeErr  error
	resumes   []bool
}

func (f *checkedFake) Probe(ctx context.Context, exec backend.Executor) (agent.Capabilities, error) {
	if f.probeErr != nil {
		return agent.Capabilities{}, f.probeErr
	}
	return f.Adapter.Probe(ctx, exec)
}

func (f *checkedFake) HasAnswer(context.Context, backend.Executor, agent.Spec, agent.NativeSessionRef) (bool, error) {
	return f.answered, f.answerErr
}

func (f *checkedFake) ValidateState(ctx context.Context, exec backend.Executor, spec agent.Spec, ref agent.NativeSessionRef) error {
	if f.stateErr != nil {
		return f.stateErr
	}
	return f.Adapter.ValidateState(ctx, exec, spec, ref)
}

func (f *checkedFake) ResumeCommand(spec agent.Spec, ref agent.NativeSessionRef) (backend.Command, error) {
	f.resumes = append(f.resumes, spec.Unanswered)
	return f.Adapter.ResumeCommand(spec, ref)
}

func (h *harness) runtimeOf(t *testing.T, info *SandboxInfo) *fake.Runtime {
	t.Helper()
	run, err := h.st.LatestRun(h.ctx, info.Sandbox.ID)
	if err != nil {
		t.Fatal(err)
	}
	return h.be.Runtime(run.RuntimeID)
}

// --new-conversation starts a conversation of Smith's own again.
func TestANewConversationReplacesTheReportedOne(t *testing.T) {
	h, info, pid := reportHarness(t)
	id := saveConversation(t, h, info)
	h.report(info.Sandbox.ID, id, pid)
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	fresh, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := fresh.Agent.NativeSessionID; got == id || got == info.Agent.NativeSessionID || fresh.Agent.NativeSource == conversationReported {
		t.Fatalf("agent = %+v", fresh.Agent)
	}
}

// The smoke check of an upgrade asks for the conversation the agent moved
// to, also when only the upgrade's own stop recorded it.
func TestUpgradeContinuesTheConversationTheAgentMovedTo(t *testing.T) {
	for _, settled := range []string{"before", "by the stop", "by the launch"} {
		h, info, pid := reportHarness(t)
		id := saveConversation(t, h, info)
		if settled == "before" {
			h.report(info.Sandbox.ID, id, pid)
		} else {
			h.note(info.Sandbox.ID, id, pid)
		}
		if settled == "by the launch" {
			// The runtime died before the report was recorded.
			h.runtimeOf(t, info).Status.State = backend.RuntimeExited
			if _, err := h.svc.Reconcile(h.ctx); err != nil {
				t.Fatal(err)
			}
			if b := h.binding(t); b.NativeSessionID == id {
				t.Fatalf("fixture: %+v", b)
			}
		}
		h.be.AddImage("smith/interactive:next", "sha256:next")
		report, err := h.svc.Upgrade(h.ctx, h.oc(), "demo", UpgradeOptions{Image: "smith/interactive:next"})
		if err != nil || !report.Resumed || report.Failure != "" || report.ConversationBefore != id || report.Conversation != id {
			t.Fatalf("settled %s: %+v %v", settled, report, err)
		}
	}
}

// A switch right after a /clear to a gateway that does not know the
// sandbox's start model drops the model, where a new conversation is
// refused: the agent was running and has to come back.
func TestAConversationWithoutAnAnswerIsNotRefusedForItsStartModel(t *testing.T) {
	h := newAuthHarness(t)
	la := &agent.LaunchAuth{Kind: auth.KindAnthropicGateway, Models: map[string]string{"primary": "company-sonnet"}}
	policy := Policy{Model: "claude-opus-5-5", ModelSource: ModelFromRequest}
	for _, unanswered := range []bool{false, true} {
		spec := &agent.Spec{Auth: la, Unanswered: unanswered, Options: map[string]string{"model": policy.Model}}
		start, err := h.svc.routeStartModel(&store.Sandbox{Name: "demo"}, authFake{fakeagent.New()}, spec, policy)
		if !unanswered {
			if ops.CodeOf(err) != auth.CodeModelNotInRoute {
				t.Fatalf("a new conversation = %+v %v", start, err)
			}
			continue
		}
		if _, passed := spec.Options["model"]; err != nil || passed || start.Model != "company-sonnet" || start.Replaced != policy.Model {
			t.Fatalf("one without an answer = %+v, options %v, %v", start, spec.Options, err)
		}
	}
}
