package sandbox

import (
	"context"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/uuidx"
)

// conversationReported is the native source of a conversation the agent
// moved to by itself: /clear and /resume in Claude Code change the
// conversation inside the running process, to an ID Smith did not choose.
const conversationReported = "agent-reported"

// staleReport is how much older than the newest report another one of the
// same process may be to count as late: hooks post in the background for up
// to three seconds each and may overtake one another. An older one than
// that means the sandbox's clock was set back.
const staleReport = 10 * time.Second

// defaultFollowWaits are the pauses before each look for the saved state of
// a reported conversation. Claude Code writes the file a moment after the
// hook of a /clear ran (measured on 2.1.358), and an operation may hold the
// sandbox; the agent's next hook reports again.
var defaultFollowWaits = []time.Duration{0, 250 * time.Millisecond, time.Second, 4 * time.Second}

// ConversationReport is what a hook of an agent says about the conversation
// the agent is in.
type ConversationReport struct {
	ID string
	// PID is the agent process the hook belongs to.
	PID int
	// At is when the hook ran, by the sandbox's clock; zero when unknown.
	At time.Time
}

// reportedConversation is a report on its way into the agent binding.
type reportedConversation struct {
	id  string
	pid int
}

// agentReports is what smithd heard from a sandbox's agent about its
// conversation since the launch.
type agentReports struct {
	// pending is what the binding does not say yet, nil when it does.
	pending *reportedConversation
	// pid and newest are the process and the time of the newest report.
	pid    int
	newest time.Time
	// following is true while a goroutine looks for the pending report's
	// state; a sandbox has one at most, however much it reports.
	following bool
}

// ReportConversation takes what a hook of a sandbox's agent says about the
// conversation it is in, and makes that conversation the one the next
// resume continues. Only the process Smith launched is heard: a background
// session inherits the hooks with the settings snapshot and has a
// conversation of its own. The report is noted before this returns, so a
// stop right after it settles it; its state is looked for in the
// background. It returns false for a report of another process than the one
// Smith launched.
func (s *Service) ReportConversation(ctx context.Context, sandboxID string, r ConversationReport) bool {
	own, follow := s.noteReport(ctx, sandboxID, r)
	if follow {
		go s.followReports(context.WithoutCancel(ctx), sandboxID)
	}
	return own
}

// noteReport keeps a report that says something the binding does not. It
// tells whether the report is one of the launched agent, as far as Smith
// knows its process, and whether the caller has to follow it.
func (s *Service) noteReport(ctx context.Context, sandboxID string, r ConversationReport) (own, follow bool) {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	binding, err := s.store.GetAgentBinding(ctx, sandboxID)
	if err != nil {
		return true, false
	}
	if handle, ok := s.handle(binding); !ok || handle.PID <= 0 || r.PID <= 0 {
		return true, false
	} else if handle.PID != r.PID {
		return false, false
	}
	if !uuidx.Valid(r.ID) {
		return true, false
	}
	st := s.reports[sandboxID]
	if st == nil {
		st = &agentReports{}
		s.reports[sandboxID] = st
	}
	if late := st.newest.Sub(r.At); st.pid == r.PID && late > 0 && late < staleReport {
		return true, false
	}
	st.pid, st.newest = r.PID, r.At
	if binding.NativeSessionID == r.ID {
		// In the recorded conversation: an earlier report is void.
		st.pending = nil
		return true, false
	}
	st.pending = &reportedConversation{id: r.ID, pid: r.PID}
	if st.following {
		return true, false
	}
	st.following = true
	return true, true
}

// isPrimary reports whether pid is the agent process of the binding's last
// launch.
func (s *Service) isPrimary(binding *store.AgentBinding, pid int) bool {
	handle, ok := s.handle(binding)
	return ok && pid > 0 && handle.PID == pid
}

// followReports looks for the state of the pending report until that is
// settled or has had its looks. Another report that comes meanwhile gets
// the later looks, so a sandbox that never stops reporting costs one look
// per pause.
func (s *Service) followReports(ctx context.Context, sandboxID string) {
	var looked reportedConversation
	for i := 0; ; i++ {
		s.reportMu.Lock()
		st := s.reports[sandboxID]
		if st.pending != nil && i > 0 && *st.pending != looked {
			i = max(1, min(i, len(s.followWaits)-2))
		}
		if st.pending == nil || i >= len(s.followWaits) {
			st.following = false
			s.reportMu.Unlock()
			return
		}
		looked = *st.pending
		s.reportMu.Unlock()
		time.Sleep(s.followWaits[i])
		s.adoptReport(ctx, sandboxID, looked)
	}
}

// adoptReport records a pending report once the conversation's state is
// there. The state is looked for without the sandbox lock, which is then
// held only for the write (lockGrace); a report that cannot be settled now
// stays pending.
func (s *Service) adoptReport(ctx context.Context, sandboxID string, r reportedConversation) {
	if !s.isPending(sandboxID, r) {
		return
	}
	sess, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		return
	}
	run, err := s.latestRun(ctx, sandboxID)
	if err != nil {
		return
	}
	binding, err := s.store.GetAgentBinding(ctx, sandboxID)
	if err != nil {
		return
	}
	exec, ad, spec, ok := s.agentContext(sess, run, binding)
	if !ok || ad.ValidateState(ctx, exec, spec, agent.NativeSessionRef{ID: r.id, Source: conversationReported}) != nil {
		return
	}
	v, _ := s.locks.LoadOrStore(sandboxID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	if !mu.TryLock() {
		return
	}
	defer mu.Unlock()
	// An operation may have settled the report or launched another agent
	// since the look.
	if !s.isPending(sandboxID, r) {
		return
	}
	if binding, err = s.store.GetAgentBinding(ctx, sandboxID); err != nil {
		return
	}
	if s.isPrimary(binding, r.pid) {
		s.applyReport(binding, r)
		if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
			s.log.Warn("cannot record the conversation the agent moved to", "sandbox", sess.Name, "conversation", r.id, "error", err)
			return
		}
	}
	s.forgetReport(sandboxID, r)
}

func (s *Service) isPending(sandboxID string, r reportedConversation) bool {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	st := s.reports[sandboxID]
	return st != nil && st.pending != nil && *st.pending == r
}

// pendingReport returns the report the binding does not say yet.
func (s *Service) pendingReport(sandboxID string) (reportedConversation, bool) {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	st := s.reports[sandboxID]
	if st == nil || st.pending == nil {
		return reportedConversation{}, false
	}
	return *st.pending, true
}

// NextConversation is the conversation the next resume of a sandbox's agent
// continues, as far as its reports tell now.
func (s *Service) NextConversation(binding *store.AgentBinding) string {
	if r, ok := s.pendingReport(binding.SandboxID); ok && s.isPrimary(binding, r.pid) {
		return r.id
	}
	return binding.NativeSessionID
}

// forgetReport drops a report, unless a newer one took its place.
func (s *Service) forgetReport(sandboxID string, r reportedConversation) {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	if st := s.reports[sandboxID]; st != nil && st.pending != nil && *st.pending == r {
		st.pending = nil
	}
}

// forgetReports drops what the previous process of a sandbox's agent said
// and the binding does not say.
func (s *Service) forgetReports(sandboxID string) {
	if r, ok := s.pendingReport(sandboxID); ok {
		s.forgetReport(sandboxID, r)
	}
}

// applyReport puts a report whose state was found into the binding.
func (s *Service) applyReport(binding *store.AgentBinding, r reportedConversation) {
	s.log.Info("the agent moved to another conversation", "sandbox", binding.SandboxID, "from", binding.NativeSessionID, "to", r.id)
	binding.NativeSessionID, binding.NativeSource = r.id, conversationReported
	binding.ConversationSeen = true
	clearPendingConversation(binding)
	binding.UpdatedAt = s.now()
}

// settleReport records, for an agent that has ended, the conversation it
// last reported when the binding does not say it yet: the agent was stopped
// right after a /clear, or an operation held the sandbox. A check that
// fails without an answer keeps the report for the next launch. The caller
// holds the sandbox lock and persists the binding when it changed.
func (s *Service) settleReport(ctx context.Context, exec backend.Executor, binding *store.AgentBinding, ad agent.Adapter, spec agent.Spec) bool {
	r, ok := s.pendingReport(binding.SandboxID)
	if !ok || !s.isPrimary(binding, r.pid) {
		return false
	}
	err := ad.ValidateState(ctx, exec, spec, agent.NativeSessionRef{ID: r.id, Source: conversationReported})
	if err != nil && ops.CodeOf(err) != agent.CodeStateMissing {
		s.log.Warn("cannot check the conversation the agent moved to", "sandbox", binding.SandboxID, "conversation", r.id, "error", err)
		return false
	}
	s.forgetReport(binding.SandboxID, r)
	if err != nil {
		s.log.Info("the conversation the agent moved to has no saved state; the recorded one stays", "sandbox", binding.SandboxID, "conversation", r.id)
		return false
	}
	s.applyReport(binding, r)
	return true
}

// settleEndedReport is settleReport for a sandbox stop that finds the agent
// already ended and has only the registry rows.
func (s *Service) settleEndedReport(ctx context.Context, sess *store.Sandbox, run *store.Run, binding *store.AgentBinding) {
	exec, ad, spec, ok := s.agentContext(sess, run, binding)
	if !ok || !s.settleReport(ctx, exec, binding, ad, spec) {
		return
	}
	if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
		s.log.Warn("cannot record the conversation the agent moved to", "sandbox", sess.Name, "error", err)
	}
}
