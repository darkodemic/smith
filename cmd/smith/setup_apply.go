package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// applyProgress turns the applier's log into step lines. The applier
// writes "ID STATUS" when a step ends; the plan says which step comes
// next, so that one runs as the animated line until its own log line
// arrives. Any other log line is a note.
type applyProgress struct {
	u     *ui.UI
	steps []setup.Step
	next  int
	task  *ui.Task
	part  []byte
}

func newApplyProgress(u *ui.UI, steps []setup.Step, runs bool) *applyProgress {
	p := &applyProgress{u: u, steps: steps}
	if runs {
		p.begin()
	}
	return p
}

// begin starts the line of the next step, if there is one.
func (p *applyProgress) begin() {
	if p.next < len(p.steps) {
		p.task = p.u.Begin(stepLabel(p.steps[p.next]))
	}
}

func (p *applyProgress) Write(b []byte) (int, error) {
	p.part = append(p.part, b...)
	for {
		i := bytes.IndexByte(p.part, '\n')
		if i < 0 {
			return len(b), nil
		}
		p.line(string(p.part[:i]))
		p.part = p.part[i+1:]
	}
}

func (p *applyProgress) line(s string) {
	fields := strings.Fields(s)
	if p.task == nil || len(fields) != 2 || fields[0] != p.steps[p.next].ID {
		if strings.TrimSpace(s) != "" {
			p.u.Note(s)
		}
		return
	}
	t, label := p.task, stepLabel(p.steps[p.next])
	p.task = nil
	p.next++
	switch fields[1] {
	case "done":
		t.Done("")
	case "failed":
		t.Fail("")
		return
	case "deferred":
		t.Skip(label + ", deferred: runs as the operator")
	default:
		t.Done(label + ": " + fields[1])
	}
	p.begin()
}

// close ends a step line the applier never reported, which happens when it
// refuses before running anything.
func (p *applyProgress) close() {
	if len(p.part) > 0 {
		p.line(string(p.part))
		p.part = nil
	}
	if p.task != nil {
		p.task.Discard()
		p.task = nil
	}
}

// stepLabel names a plan step on its line the way the plan does:
// "install Smith binaries [binaries]".
func stepLabel(s setup.Step) string {
	title := s.Title
	if title != "" {
		title = strings.ToLower(title[:1]) + title[1:]
	}
	return title + " [" + s.ID + "]"
}

// printFailedStep shows what the failing step printed, where the partial
// state went and how to recover. The output is what an operator needs to
// see; the rollback list is kept for the case where a re-run is not wanted.
func (a *app) printFailedStep(report *setup.Report) {
	u := a.out()
	for _, r := range report.Results {
		if r.Status != "failed" || strings.TrimSpace(r.Output) == "" {
			continue
		}
		// Right under the failed step's line, also with -q: the error
		// that follows points at this output.
		out := newChildOutput(u, false, false)
		_, _ = io.WriteString(out, strings.TrimRight(r.Output, "\n")+"\n")
		out.Close(false)
	}
	if report.PartialState != "" {
		u.Note("what was installed so far is recorded in " + report.PartialState + " (partial)")
		u.Detail("fix the cause and re-run `smith install` and `--apply`; the plan repairs a partial install")
		u.Detail("`smith uninstall` removes exactly what is recorded")
	}
	if len(report.Rollback) > 0 {
		u.Info("rollback commands for the completed steps, if you prefer to undo instead of re-running")
		for _, c := range report.Rollback {
			u.Detail("$ " + strings.Join(c, " "))
		}
	}
}

// Reviewed plans (ADR-0013). The file lives in the operator's state
// directory; under sudo the operator is found through SUDO_USER.
const (
	setupPlanFile     = "last-setup-plan.json"
	uninstallPlanFile = "last-uninstall-plan.json"
)

type reviewedPlan struct {
	Hash      string                  `json:"hash"`
	Answers   setup.Answers           `json:"answers"`
	Uninstall *setup.UninstallAnswers `json:"uninstall,omitempty"`
	LockPath  string                  `json:"lock_path,omitempty"`
	DistDir   string                  `json:"dist_dir,omitempty"`
	StatePath string                  `json:"state_path,omitempty"`
	SavedAt   time.Time               `json:"saved_at"`
	// Sections are the per-part hashes of the reviewed plan, so a refused
	// apply can say which part changed instead of only that it did.
	Sections map[string]string `json:"sections,omitempty"`
	// Version, Commit and Binary identify the smith that produced the plan.
	// A different build derives the plan differently, so its hash cannot
	// match; that is the most common reason an apply is refused, and
	// without recording it the message would blame the host instead.
	Version string `json:"version,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Binary  string `json:"binary,omitempty"`
}

// selfPath is the absolute path of the running smith, for the saved plan.
func selfPath() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return ""
}

// explainRefusedApply turns a hash mismatch into the reason for it. The hash
// stays the authority; this only names what changed, in the order that makes
// the operator's next command obvious.
func explainRefusedApply(saved *reviewedPlan, plan *setup.Plan, approved, planFile string) error {
	base := "the approved hash does not match this plan"
	// The same explanation serves both commands; the plan says which one the
	// operator re-runs.
	command := "install"
	if plan.Kind == setup.PlanUninstall {
		command = "uninstall"
	}
	// A different build is the first thing to rule out: it derives the plan
	// differently, so nothing about the host has to have changed.
	if saved != nil && saved.Hash == approved && saved.Version != "" &&
		(saved.Version != version.Version || saved.Commit != version.Commit) {
		remedy := "run the same binary for both steps"
		if saved.Binary != "" {
			remedy = "apply with the binary that produced the plan: sudo " + saved.Binary + " " + command + " --apply --approved " + approved
		}
		return ops.Newf(ops.CategoryPrecondition,
			"%s: it was reviewed with smith %s (%s) and this is smith %s (%s)",
			base, saved.Version, saved.Commit, version.Version, version.Commit).
			WithRemediation(remedy + ", or re-run `smith " + command + "` with this one and approve the new hash")
	}
	if saved != nil && saved.Hash == approved {
		if changed := setup.ChangedSections(saved.Sections, plan.Sections()); len(changed) > 0 {
			return ops.Newf(ops.CategoryPrecondition, "%s; %s changed since it was reviewed",
				base, strings.Join(changed, " and ")).
				WithRemediation("re-run `smith " + command + "` as the operator, review the new plan and pass its hash with --approved")
		}
	}
	if saved != nil && saved.Hash != approved && approved != "" {
		return ops.Newf(ops.CategoryPrecondition, "%s; the saved plan in %s has the hash %s", base, planFile, saved.Hash).
			WithRemediation("pass that hash, or re-run `smith " + command + "` to review a fresh plan")
	}
	return ops.New(ops.CategoryPrecondition, base+"; the host or the inputs changed since the plan was reviewed").
		WithRemediation("re-run `smith " + command + "` as the operator, review the plan again and pass its hash with --approved")
}

// reviewedPlanPath is the path of a file in the client's state directory,
// where the reviewed plan and the records of the machine sync live (see
// core.StatePath).
func reviewedPlanPath(name string) string { return core.StatePath(name) }

func saveReviewedPlan(path string, rp reviewedPlan) (string, error) {
	if path == "" {
		return "", ops.New(ops.CategoryPrecondition, "no home directory to save the reviewed plan in")
	}
	if os.Geteuid() == 0 {
		// Root never writes into the operator's home; a root-run plan is
		// reviewed on screen and applied with flags.
		return "", ops.New(ops.CategoryPrecondition, "plans are saved only when reviewed as the operator")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(rp, "", "  ")
	if err != nil {
		return "", err
	}
	return path, atomicfile.Write(path, append(data, '\n'), 0o600)
}

func loadReviewedPlan(path string) (*reviewedPlan, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var rp reviewedPlan
	if err := json.Unmarshal(data, &rp); err != nil {
		return nil, err
	}
	return &rp, nil
}

// packageLockPath is where a package build finds the version lock: the
// package installs the images tree, lock included, under the data directory
// (mirroring images/versions.lock.yaml in the repository).
func packageLockPath() string {
	return filepath.Join(paths.Datadir, "images", "versions.lock.yaml")
}

// absOrSame makes a path absolute so the saved plan does not depend on the
// working directory of the later apply.
func absOrSame(p string) string {
	if p == "" {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
