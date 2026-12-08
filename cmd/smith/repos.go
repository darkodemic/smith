package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/repos"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

// Repository and task flags shared by `create`, `start` and `project add`
// (ADR-0015 Decisions 1 and 3, milestone M10b).

// repoFlags collects --repo, --repos-from-path, --primary, --no-repo-limit
// and, with --repos-from-path, --yes.
type repoFlags struct {
	repos   []string
	from    string
	primary string
	noLimit bool
	yes     bool
}

func (f *repoFlags) bind(cmd *cobra.Command, withFrom bool) {
	cmd.Flags().StringArrayVar(&f.repos, "repo", nil, "repository to clone into /workspace/<name>: URL[#REF] or NAME=URL[#REF], https only (repeatable)")
	cmd.Flags().StringVar(&f.primary, "primary", "", "name of the primary repository, whose .smith.yaml the project reads (default: the first)")
	cmd.Flags().BoolVar(&f.noLimit, "no-repo-limit", false, fmt.Sprintf("accept more than %d repositories", repos.MaxRepos))
	if withFrom {
		cmd.Flags().StringVar(&f.from, "repos-from-path", "", "directory to scan (depth 3) for git checkouts; each origin is rewritten to its https URL")
		cmd.Flags().BoolVar(&f.yes, "yes", false, "add the scanned repositories without asking (needed without a terminal)")
	}
}

// resolveWith parses the explicit entries, scans the directory when given,
// and finalizes the list. The checkouts a scan found are one step with a
// detail each, and every checkout it skipped is a note, so the operator
// sees what the sandbox will not have. A scan that found checkouts is
// confirmed before the list is used, with no as the default when it found
// more than one; --yes skips the question.
func (f *repoFlags) resolveWith(ctx context.Context, a *app) ([]repos.Spec, error) {
	u := a.out()
	explicit := make([]repos.Spec, 0, len(f.repos))
	for _, v := range f.repos {
		s, err := repos.ParseFlag(v)
		if err != nil {
			return nil, err
		}
		explicit = append(explicit, s)
	}
	list := explicit
	if f.from != "" {
		res, err := repos.Scan(ctx, f.from, nil)
		if err != nil {
			return nil, err
		}
		if err := repos.CheckCount(len(explicit)+len(res.Repos), f.noLimit); err != nil {
			return nil, err
		}
		n := len(res.Repos)
		if n > 0 && !f.yes && !a.interactive() {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the scan of %s found %d git %s and there is no terminal to confirm them on", tildePath(f.from), n, plural(n, "checkout", "checkouts")).
				WithRemediation("run it on a terminal, or pass --yes to add every scanned repository")
		}
		if n > 0 {
			arrow := ui.StripSGR(u.ErrStyle().Symbol(ui.Pointer))
			u.Step(ui.OK, fmt.Sprintf("found %d git %s under %s", n, plural(n, "checkout", "checkouts"), tildePath(f.from)))
			for _, r := range res.Repos {
				u.Detail(tildePath(r.Dir) + " " + arrow + " " + r.Spec.URL)
			}
		}
		for _, skipped := range res.Skipped {
			u.Note("skipped " + skipped)
		}
		if n > 0 && !f.yes {
			question := "Add the 1 scanned repository?"
			if n > 1 {
				question = fmt.Sprintf("Found %d git repositories. Add all %d?", n, n)
			}
			ok, err := a.confirmDefault(question, n == 1)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, ops.New(ops.CategoryPrecondition, "stopped: the scanned repositories were not accepted").
					WithRemediation("scan the project's own root with --repos-from-path, or name the repositories with --repo")
			}
		}
		list = repos.Merge(explicit, res.Specs())
	}
	if err := repos.CheckCount(len(list), f.noLimit); err != nil {
		return nil, err
	}
	return repos.Finalize(list, f.primary)
}

// wireRepos converts a finalized list into the project.add wire shape.
func wireRepos(list []repos.Spec) []controlapi.ProjectRepo {
	out := make([]controlapi.ProjectRepo, 0, len(list))
	for _, r := range list {
		out = append(out, controlapi.ProjectRepo{Name: r.Name, URL: r.URL, Ref: r.Ref, Primary: r.Primary})
	}
	return out
}

// taskFlags collects --task and --task-file, which are mutually exclusive.
type taskFlags struct {
	text string
	file string
}

func (f *taskFlags) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.text, "task", "", "task text handed to the agent as the first prompt of a new conversation")
	cmd.Flags().StringVar(&f.file, "task-file", "", "file with the task text (at most 256 KiB); exclusive with --task")
}

// resolve returns the task text: the flag, or the file's content.
func (f *taskFlags) resolve() (string, error) {
	if f.text != "" && f.file != "" {
		return "", ops.New(ops.CategoryInvalidInput, "--task and --task-file are exclusive; give one of them")
	}
	text := f.text
	if f.file != "" {
		fh, err := os.Open(filepath.Clean(f.file))
		if err != nil {
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+f.file)
		}
		defer func() { _ = fh.Close() }()
		data, err := readAll(fh, sandbox.MaxTaskBytes+1)
		if err != nil {
			return "", ops.Wrap(ops.CategoryInvalidInput, err, "cannot read "+f.file)
		}
		if len(data) > sandbox.MaxTaskBytes {
			return "", ops.Newf(ops.CategoryInvalidInput, "%s is larger than %d bytes", f.file, sandbox.MaxTaskBytes).
				WithRemediation("shorten the task or put the details into the repository and refer to them")
		}
		text = string(data)
		if strings.TrimSpace(text) == "" {
			return "", ops.Newf(ops.CategoryInvalidInput, "%s holds no task text", f.file)
		}
	}
	if err := sandbox.ValidateTask(text); err != nil {
		return "", err
	}
	return text, nil
}

// repoLines renders the repository rows of a sandbox for inspect.
func repoLines(rows []store.SandboxRepo) [][2]string {
	out := make([][2]string, 0, len(rows))
	for _, r := range rows {
		desc := r.Status + "  " + r.URL
		if r.Ref != "" {
			desc += "#" + r.Ref
		}
		desc += " -> /workspace/" + r.Name
		if r.Primary {
			desc += " (primary)"
		}
		if r.Head != "" {
			desc += " @" + r.Head
		}
		if r.Reason != "" {
			desc += "; " + r.Reason
		}
		for _, w := range r.Warnings {
			desc += "; warning: " + w
		}
		out = append(out, [2]string{"repo " + r.Name, desc})
	}
	return out
}

// taskLine renders the task view for inspect.
func taskLine(t *sandbox.TaskInfo) string {
	if t == nil {
		return ""
	}
	line := fmt.Sprintf("%q (%d bytes", t.Preview, t.Bytes)
	if t.HandedAt != nil {
		line += ", handed to the agent " + t.HandedAt.Local().Format("2006-01-02 15:04")
	} else {
		line += ", not handed over yet"
	}
	return line + "; " + t.Path + ")"
}
