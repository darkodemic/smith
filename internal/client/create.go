package client

import (
	"context"
	"os/exec"
	"strings"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/gitenv"
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/ops"
)

// NewSandbox is a sandbox to create, in the fields a front end fills
// (sandbox.CreateRequest). What it leaves empty comes from the project's
// defaults, then from the configuration. The request type of the daemon
// has more: resource limits, an explicit repository list, an environment.
// The CLI, which has a flag for each, sends that type itself through
// CreateSandboxInto.
type NewSandbox struct {
	// Name may be empty when Project is set: the sandbox is then named
	// <project>-<n>, the lowest free number.
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	// Task is handed to the agent as the first prompt of its conversation.
	Task string `json:"task,omitempty"`
	// Adapter is the coding agent: claude, codex or fake. It may be empty
	// when the project has a default agent.
	Adapter string `json:"adapter"`
	Model   string `json:"model,omitempty"`
	// GitIdentity is whom the sandbox's commits name when no forge profile
	// sets one (ADR-0021 D6).
	GitIdentity *gitident.Identity `json:"git_identity,omitempty"`
}

// Check refuses what the daemon would refuse or what could never be
// addressed, before anything is sent: the conditions `smith create` checks
// before it connects, worded for a form instead of for flags.
func (n NewSandbox) Check() error {
	if IsNumber(n.Name) {
		// A bare number means <project>-N on the command line (ADR-0018
		// D3), so a sandbox literally named 2 could never be addressed.
		return ops.Newf(ops.CategoryInvalidInput, "sandbox name %q is a bare number, which the command line reads as a sandbox number", n.Name).
			WithRemediation("include a letter in the name, or leave the name out in a project to get <project>-N")
	}
	if n.Name == "" && n.Project == "" {
		return ops.New(ops.CategoryInvalidInput, "a sandbox needs a name, or a project to name it after")
	}
	if n.Adapter == "" && n.Project == "" {
		// The agent is the one choice with no safe default: it decides
		// which coding agent runs and which credential it may use. Only a
		// project can supply one.
		return ops.New(ops.CategoryInvalidInput, "a sandbox without a project needs its agent named: it decides which coding agent the sandbox runs")
	}
	return nil
}

// IsNumber reports whether s is a bare decimal number, the short form of a
// numbered sandbox name (ADR-0018 D3).
func IsNumber(s string) bool {
	if s == "" || len(s) > 9 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CreateStepText is the text of the running step of a create.
func CreateStepText(name, project string) string {
	switch {
	case name != "":
		return "creating " + name
	case project != "":
		return "creating a sandbox of " + project
	}
	return "creating a sandbox"
}

// CreateSandboxInto creates a sandbox from the request type of the caller
// and decodes its state into out. The sandbox is not started.
func CreateSandboxInto(ctx context.Context, s *Session, req, out any, progress func(control.Progress)) error {
	return s.Call(ctx, controlapi.MethodSandboxCreate, req, out, progress, LifecycleTimeout)
}

// CreateSandbox creates a sandbox as a step of r and, with start, starts
// it as a second step. It returns the sandbox as it is after the last step
// that succeeded; when the start fails the sandbox exists, and the error
// says why it did not start.
func CreateSandbox(ctx context.Context, s *Session, r Reporter, req NewSandbox, start bool, hooks LifecycleHooks) (*SandboxDetails, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	var d SandboxDetails
	t := r.Begin(CreateStepText(req.Name, req.Project))
	err := CreateSandboxInto(ctx, s, req, &d, ProgressTo(t))
	if err := EndTask(t, err, "created "+d.Sandbox.Name); err != nil {
		return nil, err
	}
	if !start {
		return &d, nil
	}
	name := d.Sandbox.Name
	started, err := RunLifecycle(ctx, s, r, controlapi.MethodSandboxStart, name, controlapi.StartParams{Name: name}, hooks)
	if err != nil {
		return &d, err
	}
	return started, nil
}

// GitRunner runs git with args in dir and returns its standard output.
type GitRunner func(ctx context.Context, dir string, args ...string) (string, error)

// ExecGit is the GitRunner that runs the git of this device, with prompts
// off and without the variables a git hook exports (internal/gitenv).
func ExecGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(gitenv.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	return string(out), err
}

// HostGitIdentity is the person's own git identity as git resolves it in
// dir, which goes along with a create as the sandbox's fallback identity
// (ADR-0021 D6). It returns nil when git has none or an incomplete one.
// file is the configuration file the email comes from, empty when git did
// not name one.
func HostGitIdentity(ctx context.Context, run GitRunner, dir string) (id *gitident.Identity, file string) {
	get := func(key string) string {
		out, err := run(ctx, dir, "config", "--get", key)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}
	id, err := gitident.New(get("user.name"), get("user.email"))
	if err != nil || id == nil {
		return nil, ""
	}
	if out, err := run(ctx, dir, "config", "--show-origin", "--get", "user.email"); err == nil {
		if src, _, ok := strings.Cut(strings.TrimSpace(out), "\t"); ok && strings.HasPrefix(src, "file:") {
			file = strings.TrimPrefix(src, "file:")
		}
	}
	return id, file
}
