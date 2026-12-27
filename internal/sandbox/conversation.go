package sandbox

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// pendingKey is the launch config key of PendingConversation.
const pendingKey = "conversation_pending_since"

// PendingConversation marks a launch whose conversation the adapter could
// not name yet: the agent runs, and it records the conversation at its
// first turn (Codex 0.171.0, T-0034). It is recorded in the agent binding's
// launch config, next to StartModel, and leaves it when the ID is
// collected, when the agent has ended without a conversation, or when the
// conversation is given up for a fresh one.
type PendingConversation struct {
	// Since is the launch time by the sandbox's clock and in its zone (RFC
	// 3339), which the adapter needs to tell this launch's conversation
	// from older ones in the same home.
	Since string `json:"conversation_pending_since,omitempty"`
}

// record adds the mark to a launch config document and returns it.
func (p PendingConversation) record(doc map[string]any) map[string]any {
	if p.Since != "" {
		doc[pendingKey] = p.Since
	}
	return doc
}

// RecordedPendingConversation reads the mark from a binding's launch
// config; zero when the conversation is known or the agent never started.
func RecordedPendingConversation(binding *store.AgentBinding) PendingConversation {
	var p PendingConversation
	if binding == nil || len(binding.LaunchConfig) == 0 {
		return p
	}
	_ = json.Unmarshal(binding.LaunchConfig, &p)
	return p
}

// clearPendingConversation takes the mark out of the binding's launch
// config and leaves every other key as it is.
func clearPendingConversation(binding *store.AgentBinding) {
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal(binding.LaunchConfig, &doc); err != nil {
		return
	}
	if _, ok := doc[pendingKey]; !ok {
		return
	}
	delete(doc, pendingKey)
	if out, err := json.Marshal(doc); err == nil {
		binding.LaunchConfig = out
	}
}

// launchClock reads the wall-clock time inside the sandbox, to the second
// and with the sandbox's zone (RFC 3339). An agent that names its
// conversation file after its own start uses that clock and that zone, and
// neither has to agree with the host's. env is the launch's environment:
// a TZ in it moves the agent's zone, so the reading gets the same one. A
// sandbox that cannot tell the time gets the host's, in UTC.
func (s *Service) launchClock(ctx context.Context, exec backend.Executor, user string, env []string) string {
	cmd := backend.Command{Argv: []string{"/usr/bin/date", "+%Y-%m-%dT%H:%M:%S%:z"}, User: user}
	for _, kv := range env {
		if strings.HasPrefix(kv, "TZ=") {
			cmd.Env = []string{kv}
		}
	}
	if res, err := exec.Exec(ctx, cmd); err == nil && res.ExitCode == 0 {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(res.Stdout))); err == nil {
			return t.Format(time.RFC3339)
		}
	}
	return s.now().UTC().Truncate(time.Second).Format(time.RFC3339)
}

// collection is what asking for a pending conversation came to.
type collection int

const (
	// collectionNone: there was nothing to ask for, or the adapter could
	// not be asked; the binding is as it was.
	collectionNone collection = iota
	// collectionDone: the ID is in the binding and the mark is gone.
	collectionDone
	// collectionPending: the agent has recorded no conversation for the
	// launch.
	collectionPending
)

// collectConversation asks the adapter for the conversation of a launch
// that could not name it, and records the ID in the binding when the agent
// has written it by now. The runtime must run; the caller persists the
// binding. It is asked at the agent's stop, at a sandbox stop, at a
// reconcile and before the next launch decides between a resume and a
// start, and `smith inspect` shows what it would find.
func (s *Service) collectConversation(ctx context.Context, exec backend.Executor, binding *store.AgentBinding, ad agent.Adapter, spec agent.Spec) collection {
	pending := RecordedPendingConversation(binding)
	if binding.NativeSessionID != "" || pending.Since == "" {
		return collectionNone
	}
	spec.Options = map[string]string{"started_at": pending.Since, "conversation_generation": strconv.Itoa(generationOf(binding))}
	nref, err := ad.CollectSandboxRef(ctx, exec, spec)
	switch {
	case err == nil && nref.ID != "":
		binding.NativeSessionID, binding.NativeSource = nref.ID, nref.Source
		clearPendingConversation(binding)
		binding.UpdatedAt = s.now()
		return collectionDone
	case ops.CodeOf(err) == agent.CodeConversationPending:
		return collectionPending
	}
	return collectionNone
}

// settleConversation is collectConversation for an agent that has ended:
// what it wrote is all there will be. A launch that left no conversation
// is given up, so that nothing written in the home afterwards, by a Codex
// somebody runs by hand, is taken for it. It reports whether the binding
// changed; the caller persists it.
func (s *Service) settleConversation(ctx context.Context, exec backend.Executor, binding *store.AgentBinding, ad agent.Adapter, spec agent.Spec) bool {
	switch s.collectConversation(ctx, exec, binding, ad, spec) {
	case collectionDone:
		s.log.Info("collected the conversation of the agent's launch", "sandbox", binding.SandboxID, "conversation", binding.NativeSessionID)
		return true
	case collectionPending:
		clearPendingConversation(binding)
		binding.UpdatedAt = s.now()
		return true
	}
	return false
}

// pendingContext resolves what a collection needs from the registry rows
// of a sandbox whose runtime runs.
func (s *Service) pendingContext(sess *store.Sandbox, run *store.Run, binding *store.AgentBinding) (backend.Executor, agent.Adapter, agent.Spec, bool) {
	if binding == nil || binding.NativeSessionID != "" || RecordedPendingConversation(binding).Since == "" {
		return nil, nil, agent.Spec{}, false
	}
	return s.agentContext(sess, run, binding)
}

// agentContext resolves what asking an adapter about a sandbox's
// conversation needs from its registry rows.
func (s *Service) agentContext(sess *store.Sandbox, run *store.Run, binding *store.AgentBinding) (backend.Executor, agent.Adapter, agent.Spec, bool) {
	ref, ok := runtimeRef(sess, run)
	if !ok {
		return nil, nil, agent.Spec{}, false
	}
	ad, err := s.adapter(binding.Adapter)
	if err != nil {
		return nil, nil, agent.Spec{}, false
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return nil, nil, agent.Spec{}, false
	}
	return s.backend.Executor(ref), ad, agent.Spec{SandboxID: sess.ID, Workspace: policy.Workspace, Home: policy.Home, Env: policy.Env}, true
}

// collectPendingConversation collects for a caller that holds the sandbox
// lock, has only the registry rows and knows that the runtime runs: the
// reconcile, and the stop of a sandbox whose agent ended by itself. A
// running agent keeps its mark while it has written nothing; an ended one
// is settled. The binding is written when it changed.
func (s *Service) collectPendingConversation(ctx context.Context, sess *store.Sandbox, run *store.Run, binding *store.AgentBinding) {
	exec, ad, spec, ok := s.pendingContext(sess, run, binding)
	if !ok {
		return
	}
	changed := false
	switch AgentState(binding.ObservedAgentState) {
	case AgentRunning, AgentStarting, AgentStopping:
		changed = s.collectConversation(ctx, exec, binding, ad, spec) == collectionDone
	default:
		changed = s.settleConversation(ctx, exec, binding, ad, spec)
	}
	if changed {
		if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
			s.log.Warn("cannot record the collected conversation", "sandbox", sess.Name, "error", err)
		}
	}
}

// showPendingConversation puts into an inspect's view the conversation a
// running agent has recorded since its start. An inspect takes no lock and
// writes nothing, so the ID is shown only: the registry gets it from the
// next operation that collects.
func (s *Service) showPendingConversation(ctx context.Context, sess *store.Sandbox, info *SandboxInfo) {
	if info.Runtime == nil || info.Runtime.State != backend.RuntimeRunning {
		return
	}
	exec, ad, spec, ok := s.pendingContext(sess, info.Run, info.Agent)
	if !ok {
		return
	}
	seen := *info.Agent
	if s.collectConversation(ctx, exec, &seen, ad, spec) == collectionDone {
		info.Agent = &seen
	}
}
