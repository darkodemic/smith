package sandbox

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/terminal"
)

// ---- Reconcile --------------------------------------------------------------

// Startup prepares a freshly started daemon: every persisted sandbox lock
// belongs to a previous instance whose in-flight operations are about to be
// failed, so they are cleared before the first reconciliation. The RPC
// reconcile never does this because it runs beside live operations.
func (s *Service) Startup(ctx context.Context) (*ReconcileReport, error) {
	if _, err := s.store.ClearLocks(ctx); err != nil {
		return nil, err
	}
	// Only a fresh daemon knows that every operation the journal still
	// shows as running is dead: it was this process's predecessor that ran
	// them. The RPC reconcile must not do this, because the operations it
	// would mark failed are alive in this very process.
	errJSON, _ := json.Marshal(ops.New(ops.CategoryInternal, "daemon restarted while the operation was in progress").WithRemediation("inspect the sandbox and retry the command"))
	n, err := s.store.FailInFlightOperations(ctx, errJSON, s.now())
	if err != nil {
		return nil, err
	}
	s.finishInterruptedPurges(ctx)
	report, err := s.Reconcile(ctx)
	if err != nil {
		return nil, err
	}
	report.OperationsFailed = n
	return report, nil
}

// Reconcile records the observed state of every runtime; the daemon runs it
// at start (through Startup) and the operator through `smith reconcile`. It
// never stops or deletes anything: a live runtime is adopted, a missing one
// is recorded as stopped with its identity and data intact, and runtimes
// carrying Smith labels without a registry row are reported as orphans. A
// sandbox whose lock an operation holds is skipped and reported as such:
// the operation owns its rows, and a reconcile writing a snapshot over
// them would re-pin the image a start just replaced or sweep the token it
// just published.
func (s *Service) Reconcile(ctx context.Context) (*ReconcileReport, error) {
	report := &ReconcileReport{}
	now := s.now()
	expired, err := s.store.ExpireLocks(ctx, now)
	if err != nil {
		return nil, err
	}
	report.LocksExpired = expired

	runtimes, err := s.backend.ListRuntimes(ctx)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "runtimes cannot be listed: "+err.Error())
	}
	known := map[string]bool{}
	sandboxes, err := s.store.ListSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	// keep collects the sandboxes whose egress token must survive the sweep
	// below: a running or paused runtime holds the token in its environment
	// and nothing can publish it again, and a sandbox under an operation
	// may have published one a moment ago.
	keep := map[string]bool{}
	for _, sess := range sandboxes {
		if sess.DesiredRuntimeState == string(RuntimeDeleted) {
			continue
		}
		known[sess.ID] = true
		entry := SandboxReconcile{SandboxID: sess.ID, Name: sess.Name, Previous: RuntimeState(sess.ObservedRuntimeState)}
		v, _ := s.locks.LoadOrStore(sess.ID, &sync.Mutex{})
		mu := v.(*sync.Mutex)
		if !mu.TryLock() {
			entry.Observed = entry.Previous
			entry.Skipped = "an operation on the sandbox is in progress"
			if b, err := s.store.GetAccessBinding(ctx, sess.ID); err == nil {
				entry.AccessObserved = AccessState(b.State)
			}
			keep[sess.ID] = true
			report.Sandboxes = append(report.Sandboxes, entry)
			continue
		}
		entry = s.reconcileOne(ctx, sess, entry, now)
		mu.Unlock()
		if entry.Observed == RuntimeRunning || entry.Observed == RuntimePaused || entry.Error != "" {
			keep[sess.ID] = true
		}
		report.Sandboxes = append(report.Sandboxes, entry)
	}
	for _, rt := range runtimes {
		if !known[rt.SandboxID] {
			report.Orphans = append(report.Orphans, rt)
		}
	}
	// A token may only exist for a sandbox whose runtime is alive, running
	// or paused: a crash, a failed stop or a sandbox removed while the
	// daemon was down would otherwise leave one behind that the proxy
	// still honours. A paused runtime keeps its token, because unpause
	// cannot publish a new one into the frozen container's environment.
	if s.egress != nil {
		report.EgressTokensSwept = s.egress.Sweep(keep)
	}
	return report, nil
}

// reconcileOne records the observed state of one sandbox while its lock is
// held by the caller. A backend failure is recorded in the entry, and the
// registry keeps what it had, so one unreachable runtime does not leave
// every sandbox after it in the list with stale rows.
func (s *Service) reconcileOne(ctx context.Context, sess *store.Sandbox, entry SandboxReconcile, now time.Time) SandboxReconcile {
	run, err := s.latestRun(ctx, sess.ID)
	if err != nil {
		entry.Observed, entry.Error = entry.Previous, err.Error()
		return entry
	}
	observed := RuntimeStopped
	if ref, ok := runtimeRef(sess, run); ok {
		status, err := s.backend.Inspect(ctx, ref)
		if err != nil {
			entry.Observed, entry.Error = entry.Previous, "runtime cannot be inspected: "+err.Error()
			return entry
		}
		switch status.State {
		case backend.RuntimeRunning:
			observed = RuntimeRunning
		case backend.RuntimePaused:
			observed = RuntimePaused
		case backend.RuntimeMissing:
			entry.RuntimeMissing = true
			if run.StoppedAt == nil {
				stopped := now
				run.StoppedAt = &stopped
				run.UncleanStop = true
				_ = s.store.UpdateRun(ctx, run)
			}
		default:
			if run.StoppedAt == nil {
				stopped := now
				run.StoppedAt = &stopped
				code := status.ExitCode
				run.ExitCode = &code
				run.OOMKilled = status.OOMKilled
				run.UncleanStop = true
				_ = s.store.UpdateRun(ctx, run)
			}
			if status.OOMKilled {
				// Handover 21.3: the kernel killed the runtime; that is
				// a failure the operator must see, not a clean stop.
				observed = RuntimeFailed
			}
		}
	} else if entry.Previous == RuntimeNew || entry.Previous == RuntimeProvisioning {
		observed = RuntimeFailed
	}
	if entry.Previous == RuntimeArchived {
		observed = RuntimeArchived
	}
	entry.Observed = observed
	if string(observed) != sess.ObservedRuntimeState {
		// The reconcile records what the backend shows; it is the one
		// write that is an observation, not a transition of the table.
		if err := s.setRuntimeState(ctx, sess, observed, nil); err != nil {
			entry.Error = err.Error()
			return entry
		}
	}
	if binding, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
		entry.AgentObserved = s.reconcileAgent(ctx, sess, run, binding, observed)
		if observed == RuntimeRunning {
			// An agent that had no conversation at its start may have one
			// by now, and one that ended without any never will (T-0034).
			s.collectPendingConversation(ctx, sess, run, binding)
		}
		s.reconcileExecutions(ctx, sess.ID, entry.AgentObserved)
	}
	if s.access != nil && backend.Profile(sess.Profile).Interactive() {
		entry.AccessObserved, entry.AccessError = s.reconcileAccess(ctx, sess, run, observed)
	}
	return entry
}

// reconcileAccess aligns relay and grants with the observed runtime. A
// paused runtime keeps its relay: sshd is frozen, not gone, and unpause
// brings it back without any access change. The caller holds the sandbox
// lock, so no start or stop can be changing the access state meanwhile.
func (s *Service) reconcileAccess(ctx context.Context, sess *store.Sandbox, run *store.Run, observed RuntimeState) (AccessState, string) {
	ref, _ := runtimeRef(sess, run)
	present := observed == RuntimeRunning || observed == RuntimePaused
	state, err := s.access.Reconcile(ctx, sess, ref, present)
	if err != nil {
		return state, err.Error()
	}
	return state, ""
}

func (s *Service) reconcileAgent(ctx context.Context, sess *store.Sandbox, run *store.Run, binding *store.AgentBinding, runtime RuntimeState) AgentState {
	current := AgentState(binding.ObservedAgentState)
	if current == AgentNone {
		return current
	}
	if runtime == RuntimePaused {
		// Frozen, not gone: the process cannot be observed until unpause.
		return current
	}
	if runtime != RuntimeRunning {
		if current != AgentStopped {
			_ = s.setAgentState(ctx, binding, AgentStopped, nil)
		}
		return AgentStopped
	}
	ref, ok := runtimeRef(sess, run)
	if !ok {
		return current
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return current
	}
	handle, hasHandle := s.handle(binding)
	if !hasHandle {
		if current != AgentStarting {
			return current
		}
		// A launch attempt without a handle: the daemon went down between
		// the launch and its record. Look for the agent in its pane before
		// declaring it gone.
		return s.recoverLaunchAttempt(ctx, sess, binding, ref, policy)
	}
	obs, err := s.launcherFor(policy).Inspect(ctx, s.backend.Executor(ref), handle)
	if err != nil {
		return current
	}
	next := current
	switch obs.State {
	case ProcessRunning:
		next = AgentRunning
	case ProcessExited:
		next = AgentStopped
	}
	if next != current {
		_ = s.setAgentState(ctx, binding, next, nil)
	}
	return next
}

// recoverLaunchAttempt finds, after a daemon restart, an agent that a launch
// started but never recorded: the attempt's argv names the executable, the
// terminal provider knows the pane. A found agent gets its handle and
// counts as running; one that is not there is stopped, and the next resume
// starts it afresh under the same conversation.
func (s *Service) recoverLaunchAttempt(ctx context.Context, sess *store.Sandbox, binding *store.AgentBinding, ref backend.RuntimeRef, policy Policy) AgentState {
	var attempt struct {
		Argv []string `json:"argv"`
	}
	tl, isTerminal := s.launcherFor(policy).(TerminalLauncher)
	if err := json.Unmarshal(binding.LaunchConfig, &attempt); err != nil || len(attempt.Argv) == 0 || !isTerminal || tl.Provider == nil {
		_ = s.setAgentState(ctx, binding, AgentStopped, nil)
		return AgentStopped
	}
	exec := s.backend.Executor(ref)
	aref, found, err := tl.Provider.FindAgent(ctx, exec, terminal.Ref{}, "primary", attempt.Argv[0])
	if err != nil {
		s.log.Warn("agent of an unfinished launch could not be looked for", "sandbox", sess.Name, "error", err.Error())
		return AgentStarting
	}
	if !found {
		s.log.Info("an unfinished launch left no agent; the sandbox's agent is stopped", "sandbox", sess.Name)
		_ = s.setAgentState(ctx, binding, AgentStopped, nil)
		return AgentStopped
	}
	handle := AgentHandle{Name: aref.Title, PID: aref.PID, PaneID: aref.PaneID, Command: aref.Command, Provider: tl.Provider.Name()}
	launch, _ := json.Marshal(RecordedPendingConversation(binding).record(RecordedLaunchNotes(binding).record(RecordedStartModel(binding).record(map[string]any{"handle": handle, "argv": attempt.Argv}))))
	binding.LaunchConfig = launch
	if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
		return AgentStarting
	}
	s.log.Info("adopted the agent of an unfinished launch", "sandbox", sess.Name, "pid", aref.PID, "pane", aref.PaneID)
	_ = s.setAgentState(ctx, binding, AgentRunning, nil)
	return AgentRunning
}
