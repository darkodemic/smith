package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// lateFake is an agent that cannot be given a conversation ID and records
// its conversation only at its first turn, as Codex 0.171.0 does (T-0034).
// Every start is a conversation of its own; the collection finds it by the
// launch time, once the test has said that the turn took place.
type lateFake struct {
	*fakeagent.Adapter
	launches int
	// last is the conversation of the latest start, unclaimed until the
	// collection that follows the launch names its launch time.
	last string
	// byLaunch maps a launch time to the conversation started at it.
	byLaunch map[string]string
	// written holds the conversations the agent has recorded.
	written map[string]bool
}

func newLateFake() *lateFake {
	return &lateFake{Adapter: fakeagent.New(), byLaunch: map[string]string{}, written: map[string]bool{}}
}

func (l *lateFake) Name() string { return "late" }

func (l *lateFake) StartCommand(spec agent.Spec) (backend.Command, agent.NativeSessionRef, error) {
	l.launches++
	inner := spec
	inner.Options = map[string]string{"conversation_generation": "late-" + strconv.Itoa(l.launches)}
	cmd, ref, err := l.Adapter.StartCommand(inner)
	l.last = ref.ID
	return cmd, agent.NativeSessionRef{}, err
}

func (l *lateFake) CollectSandboxRef(_ context.Context, _ backend.Executor, spec agent.Spec) (agent.NativeSessionRef, error) {
	since := spec.Options["started_at"]
	if _, err := time.Parse(time.RFC3339, since); err != nil {
		return agent.NativeSessionRef{}, ops.New(ops.CategoryPrecondition, "no launch time")
	}
	if _, known := l.byLaunch[since]; !known && l.last != "" {
		l.byLaunch[since], l.last = l.last, ""
	}
	if id := l.byLaunch[since]; l.written[id] {
		return agent.NativeSessionRef{ID: id, Source: "late-fake"}, nil
	}
	return agent.NativeSessionRef{}, ops.New(ops.CategoryPrecondition, "no conversation recorded since launch").WithCode(agent.CodeConversationPending)
}

// turn says that the agent of the latest launch had its first turn.
func (l *lateFake) turn() string {
	id := ""
	for since, c := range l.byLaunch {
		if id == "" || since > l.sinceOf(id) {
			id = c
		}
	}
	l.written[id] = true
	return id
}

func (l *lateFake) sinceOf(id string) string {
	for since, c := range l.byLaunch {
		if c == id {
			return since
		}
	}
	return ""
}

// newLateHarness is the harness with the late agent and a sandbox clock
// in a zone of its own that moves one second with every reading, so two
// launches never share their launch time.
func newLateHarness(t *testing.T) (*harness, *lateFake) {
	t.Helper()
	h := newHarness(t)
	late := newLateFake()
	h.svc.adapters["late"] = late
	clock := time.Date(2026, 11, 22, 19, 0, 0, 0, time.FixedZone("", 3600))
	h.be.Handle("/usr/bin/date", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		if len(cmd.Argv) != 2 || cmd.Argv[1] != "+%Y-%m-%dT%H:%M:%S%:z" {
			return backend.ExecResult{ExitCode: 1}, nil
		}
		clock = clock.Add(time.Second)
		return backend.ExecResult{Stdout: []byte(fmt.Sprintln(clock.Format(time.RFC3339)))}, nil
	})
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "late", Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	return h, late
}

// An agent that has not recorded its conversation at its start is a
// running agent, not a failed one. After its first turn an inspect shows
// the ID without writing it, and the stop records it.
func TestStartWithoutAConversationYetIsRunningAndCollectsLater(t *testing.T) {
	h, late := newLateHarness(t)
	info, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatalf("a start before the first turn must pass: %v", err)
	}
	if info.Agent.ObservedAgentState != string(AgentRunning) || info.Agent.NativeSessionID != "" {
		t.Fatalf("agent = %s, conversation %q", info.Agent.ObservedAgentState, info.Agent.NativeSessionID)
	}
	since := RecordedPendingConversation(info.Agent).Since
	if since != "2026-11-22T19:00:01+01:00" {
		t.Fatalf("the launch time must be the sandbox's clock in the sandbox's zone, got %q", since)
	}
	if _, ok := h.svc.handle(info.Agent); !ok {
		t.Fatal("the launch config lost the handle")
	}
	// Nothing yet: an inspect shows the mark.
	seen, err := h.svc.InspectChecked(h.ctx, "demo")
	if err != nil || seen.Agent.NativeSessionID != "" || RecordedPendingConversation(seen.Agent).Since != since {
		t.Fatalf("before the first turn: %+v %v", seen.Agent, err)
	}
	id := late.turn()
	seen, err = h.svc.InspectChecked(h.ctx, "demo")
	if err != nil || seen.Agent.NativeSessionID != id || seen.Agent.NativeSource != "late-fake" || RecordedPendingConversation(seen.Agent).Since != "" {
		t.Fatalf("after the first turn: %+v %v", seen.Agent, err)
	}
	// An inspect is a view: it takes no lock and writes nothing.
	if b := h.binding(t); b.NativeSessionID != "" || RecordedPendingConversation(b).Since != since {
		t.Fatalf("the inspect wrote the binding: %+v", b)
	}
	stopped := h.stop("demo")
	if stopped.Agent.NativeSessionID != id || RecordedPendingConversation(stopped.Agent).Since != "" {
		t.Fatalf("the stop must record %s: %+v", id, stopped.Agent)
	}
}

// The stop collects what the start could not, and the next start continues
// that conversation.
func TestStopCollectsTheConversationAndTheNextStartResumesIt(t *testing.T) {
	h, late := newLateHarness(t)
	info := h.startLate(t)
	id := late.turn()
	stopped := h.stop("demo")
	if stopped.Agent.NativeSessionID != id || !stopped.Agent.ConversationSeen {
		t.Fatalf("stop must collect %s: %+v", id, stopped.Agent)
	}
	again := h.startLate(t)
	if again.Agent.NativeSessionID != id || late.launches != 1 {
		t.Fatalf("the next start must resume %s, got %q after %d starts", id, again.Agent.NativeSessionID, late.launches)
	}
	if tr := h.homeFiles(info)[fakeagent.StateDir(agent.Spec{Home: "/home/dev"})+"/"+id+"/transcript.jsonl"]; !strings.Contains(tr, "resume") {
		t.Fatalf("transcript = %q", tr)
	}
}

// An agent stopped before its first turn has no conversation and never
// will: the launch is given up, so a conversation that appears in the home
// afterwards (a Codex somebody ran by hand) is not taken for it, and the
// next start opens a new one without an error.
func TestStopBeforeTheFirstTurnGivesTheLaunchUp(t *testing.T) {
	h, late := newLateHarness(t)
	h.startLate(t)
	if _, err := h.svc.AgentStop(h.ctx, h.oc(), "demo"); err != nil {
		t.Fatal(err)
	}
	if b := h.binding(t); b.NativeSessionID != "" || RecordedPendingConversation(b).Since != "" {
		t.Fatalf("a stop without a conversation must drop the mark: %+v", b)
	}
	foreign := late.turn()
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	seen, err := h.svc.InspectChecked(h.ctx, "demo")
	if err != nil || seen.Agent.NativeSessionID != "" {
		t.Fatalf("a later conversation was taken for the stopped launch: %+v %v", seen.Agent, err)
	}
	again, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if late.launches != 2 || again.Agent.NativeSessionID != "" || again.Agent.ObservedAgentState != string(AgentRunning) {
		t.Fatalf("starts %d, agent %+v", late.launches, again.Agent)
	}
	// The second launch is the one a later collection asks about.
	id := late.turn()
	if stopped := h.stop("demo"); stopped.Agent.NativeSessionID != id || id == foreign {
		t.Fatalf("conversation = %q, want the second launch's %q", stopped.Agent.NativeSessionID, id)
	}
}

// A runtime that dies takes the agent with it and nobody collects. The
// home keeps what the agent recorded, so the next start collects it before
// it decides between a resume and a start, and continues it instead of
// opening a second conversation.
func TestStartAfterADeadRuntimeCollectsAndResumes(t *testing.T) {
	h, late := newLateHarness(t)
	info := h.startLate(t)
	id := late.turn()
	h.be.Runtime(info.Run.RuntimeID).Status.State = backend.RuntimeExited
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	if b := h.binding(t); b.NativeSessionID != "" || RecordedPendingConversation(b).Since == "" || b.ObservedAgentState != string(AgentStopped) {
		t.Fatalf("a dead runtime cannot be asked, the mark must stay: %+v", b)
	}
	again := h.startLate(t)
	if again.Agent.NativeSessionID != id || late.launches != 1 {
		t.Fatalf("the start must continue %s, got %q after %d starts", id, again.Agent.NativeSessionID, late.launches)
	}
}

// --new-conversation gives up a conversation that was never named as well:
// the launch that follows must not collect and continue it.
func TestNewConversationGivesUpAnUncollectedOne(t *testing.T) {
	h, late := newLateHarness(t)
	info := h.startLate(t)
	since := RecordedPendingConversation(info.Agent).Since
	old := late.turn()
	// The agent ended and its stop could not ask the adapter: the binding
	// is stopped with the mark still in place.
	h.procOf(h.be.Runtime(info.Run.RuntimeID)).running = false
	b := h.binding(t)
	b.ObservedAgentState, b.DesiredAgentState = string(AgentStopped), string(AgentStopped)
	if err := h.st.UpsertAgentBinding(h.ctx, b); err != nil {
		t.Fatal(err)
	}
	if RecordedPendingConversation(h.binding(t)).Since != since {
		t.Fatal("fixture must keep the mark")
	}
	resumed, err := h.svc.AgentResume(h.ctx, h.oc(), "demo", StartOptions{NewConversation: true})
	if err != nil {
		t.Fatal(err)
	}
	if late.launches != 2 || resumed.Agent.NativeSessionID != "" {
		t.Fatalf("a fresh conversation must start, got %q after %d starts", resumed.Agent.NativeSessionID, late.launches)
	}
	fresh := late.turn()
	if stopped := h.stop("demo"); stopped.Agent.NativeSessionID != fresh || fresh == old {
		t.Fatalf("conversation = %q, want %q (old %q)", stopped.Agent.NativeSessionID, fresh, old)
	}
}

// The reconcile collects for a running agent, settles one that ended by
// itself, and the stop of a sandbox whose agent ended collects too.
func TestReconcileAndStopOfAnEndedAgentCollect(t *testing.T) {
	h, late := newLateHarness(t)
	h.startLate(t)
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	if b := h.binding(t); b.NativeSessionID != "" || RecordedPendingConversation(b).Since == "" {
		t.Fatalf("a running agent without a turn keeps its mark: %+v", b)
	}
	id := late.turn()
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	if b := h.binding(t); b.NativeSessionID != id {
		t.Fatalf("reconcile must collect %s: %+v", id, b)
	}

	// The agent ends by itself without a turn: the reconcile that notices
	// gives the launch up.
	h2, _ := newLateHarness(t)
	info2 := h2.startLate(t)
	h2.procOf(h2.be.Runtime(info2.Run.RuntimeID)).running = false
	if _, err := h2.svc.Reconcile(h2.ctx); err != nil {
		t.Fatal(err)
	}
	if b := h2.binding(t); b.ObservedAgentState != string(AgentStopped) || RecordedPendingConversation(b).Since != "" {
		t.Fatalf("an ended agent without a conversation must lose the mark: %+v", b)
	}

	// The agent ends by itself after a turn and nothing notices before the
	// sandbox's stop, which collects.
	h3, late3 := newLateHarness(t)
	info3 := h3.startLate(t)
	id3 := late3.turn()
	h3.procOf(h3.be.Runtime(info3.Run.RuntimeID)).running = false
	b := h3.binding(t)
	b.ObservedAgentState = string(AgentStopped)
	if err := h3.st.UpsertAgentBinding(h3.ctx, b); err != nil {
		t.Fatal(err)
	}
	if stopped := h3.stop("demo"); stopped.Agent.NativeSessionID != id3 {
		t.Fatalf("stop of an ended agent must collect %s: %+v", id3, stopped.Agent)
	}
}

// An export carries a conversation nobody could collect (the runtime died
// after the agent's first turn), and the import's first start finds it in
// the restored home.
func TestExportCarriesAnUncollectedConversation(t *testing.T) {
	h, late := newLateHarness(t)
	info := h.startLate(t)
	since := RecordedPendingConversation(info.Agent).Since
	id := late.turn()
	h.be.Runtime(info.Run.RuntimeID).Status.State = backend.RuntimeExited
	if _, err := h.svc.Reconcile(h.ctx); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	manifest, err := h.svc.Export(h.ctx, h.oc(), "demo", &buf, ExportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Sandbox.NativeSessionID != "" || manifest.Sandbox.ConversationPendingSince != since {
		t.Fatalf("manifest = %+v", manifest.Sandbox)
	}
	if _, err := h.svc.Import(h.ctx, h.oc(), bytes.NewReader(buf.Bytes()), ImportOptions{Name: "restored"}); err != nil {
		t.Fatal(err)
	}
	restored, err := h.svc.Start(h.ctx, h.oc(), "restored", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Agent.NativeSessionID != id || late.launches != 1 {
		t.Fatalf("the import must continue %s, got %q after %d starts", id, restored.Agent.NativeSessionID, late.launches)
	}
}

// An adapter error that is not "not yet" still fails the start.
func TestCollectionFailureOtherThanPendingFailsTheStart(t *testing.T) {
	h, late := newLateHarness(t)
	broken := &brokenLate{late}
	h.svc.adapters["late"] = broken
	_, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err == nil || !strings.Contains(err.Error(), "sessions directory is unreadable") {
		t.Fatalf("err = %v", err)
	}
	b, _ := h.st.GetAgentBinding(h.ctx, mustSandboxID(t, h, "demo"))
	if b.ObservedAgentState != string(AgentFailed) {
		t.Fatalf("agent = %s", b.ObservedAgentState)
	}
}

type brokenLate struct{ *lateFake }

func (b *brokenLate) CollectSandboxRef(context.Context, backend.Executor, agent.Spec) (agent.NativeSessionRef, error) {
	return agent.NativeSessionRef{}, ops.New(ops.CategoryBackend, "sessions directory is unreadable")
}

func (h *harness) startLate(t *testing.T) *SandboxInfo {
	t.Helper()
	info, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return info
}

// binding reads the agent binding of the sandbox "demo" from the registry.
func (h *harness) binding(t *testing.T) *store.AgentBinding {
	t.Helper()
	b, err := h.st.GetAgentBinding(h.ctx, mustSandboxID(t, h, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustSandboxID(t *testing.T, h *harness, name string) string {
	t.Helper()
	sess, err := h.svc.sandboxByName(h.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	return sess.ID
}

// The clock is read in the zone the agent runs in: a TZ of the launch's
// environment goes to the reading as well, and nothing else of it does.
func TestLaunchClockReadsTheAgentsZone(t *testing.T) {
	h := newHarness(t)
	info := h.create("demo")
	started := h.start("demo", true)
	var env []string
	h.be.Handle("/usr/bin/date", func(_ context.Context, _ *fake.Runtime, cmd backend.Command) (backend.ExecResult, error) {
		env = cmd.Env
		return backend.ExecResult{Stdout: []byte("2026-11-23T03:00:00+09:00\n")}, nil
	})
	ref, ok := runtimeRef(&info.Sandbox, started.Run)
	if !ok {
		t.Fatal("no runtime")
	}
	got := h.svc.launchClock(h.ctx, h.be.Executor(ref), "dev", []string{"SECRET=x", "TZ=Asia/Tokyo"})
	if got != "2026-11-23T03:00:00+09:00" || len(env) != 1 || env[0] != "TZ=Asia/Tokyo" {
		t.Fatalf("clock = %q, env = %v", got, env)
	}
}

// A sandbox that cannot tell the time gets the host's, to the second and
// in UTC.
func TestLaunchClockFallsBackToTheHost(t *testing.T) {
	h := newHarness(t)
	h.svc.adapters["late"] = newLateFake()
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "late", Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC().Truncate(time.Second)
	info := h.startLate(t)
	recorded := RecordedPendingConversation(info.Agent).Since
	since, err := time.Parse(time.RFC3339, recorded)
	if err != nil || !strings.HasSuffix(recorded, "Z") || since.Before(before) || since.After(time.Now().UTC()) {
		t.Fatalf("since = %q %v", recorded, err)
	}
}
