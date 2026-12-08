package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/store"
)

func (a *app) listCommand() *cobra.Command {
	var all bool
	var projectFlag string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List sandboxes",
		Long: "In a project context (--project, SMITH_PROJECT or the folder's `smith project use` binding) only that project's sandboxes are listed, " +
			"with their number in the N column; --all lists every sandbox.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if all && projectFlag != "" {
				return ops.New(ops.CategoryInvalidInput, "--all and --project exclude each other")
			}
			// The context is resolved with --all too: the N column is filled
			// only for the context project's sandboxes, because a bare
			// number on the command line resolves against that project and
			// nothing else (ADR-0018 D3).
			pc, err := a.resolveProject(projectFlag)
			if err != nil {
				return err
			}
			rows, err := a.listSandboxes(ctx)
			if err != nil {
				return err
			}
			projectName := ""
			if pc != nil {
				a.announceProject(pc)
				projectName = pc.Name
				if !all {
					rows = projectRows(rows, pc.Name)
				}
			}
			if rows == nil {
				rows = []sandbox.Summary{}
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "sandboxes", rows)
			}
			if len(rows) == 0 {
				if pc != nil {
					a.out().Info("project " + pc.Name + " has no sandbox")
				} else {
					a.out().Info("no sandboxes")
				}
				a.next(ui.NextItem{Command: "smith up", What: "a new sandbox of the project this folder is bound to"})
				return nil
			}
			table := make([][]string, 0, len(rows))
			older := 0
			now := time.Now()
			for _, r := range rows {
				last := ""
				if !r.LastActivity.IsZero() {
					last = a.timeCell(r.LastActivity, now)
				}
				authCol := r.Auth
				if authCol == "" {
					authCol = "-"
				}
				name := r.Name
				if r.OlderImage {
					name += olderImageMark
					older++
				}
				table = append(table, []string{numberOf(r.Name, projectName), name, r.Runtime, r.Agent, authCol, r.Access, r.Backend, last})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"N", "NAME", "RUNTIME", "AGENT", "AUTH", "ACCESS", "BACKEND", "LAST_ACTIVITY"}, table, func(_, col int, cell string) string {
				switch col {
				case 0, 1:
					return st.Cyan(cell)
				case 2, 3, 5:
					return paintState(st, cell)
				}
				return cell
			}, ui.TableOptions{DropFirst: []int{6, 5}})
			a.listFooter(ctx, older)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "list every sandbox, not only the context project's")
	cmd.Flags().StringVar(&projectFlag, "project", "", "list only this project's sandboxes (default: the project context)")
	return cmd
}

func (a *app) inspectCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "inspect" + sandboxRefUse,
		Short: "Show the full state of a sandbox",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name, err := a.sandboxRef(ctx, args)
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var info sandbox.SandboxInfo
			if err := core.InspectSandboxInto(ctx, cl.Session, name, true, &info); err != nil {
				return err
			}
			return a.renderInfo("sandbox", &info)
		},
	}
}

func (a *app) infoCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "info",
		Short: "Show daemon and backend information",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			info, err := core.SystemInfo(ctx, cl.Session, 0)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "info", info)
			}
			rows := [][2]string{
				{"daemon", info.Version}, {"backend", info.Backend}, {"server", info.ServerVersion + " (api " + info.APIVersion + ")"},
				{"rootless", fmt.Sprint(info.Rootless)}, {"daemon uid", fmt.Sprint(info.DaemonUID)}, {"runtime account", info.RuntimeAccount},
				{"cgroup", fmt.Sprintf("v%d %s", info.CgroupVersion, info.CgroupDriver)}, {"storage", info.StorageDriver},
				{"pause supported", fmt.Sprint(info.SupportsPause)}, {"state dir", info.StateDir}, {"control socket", info.ControlSocket},
			}
			for _, b := range info.Backends {
				if b.Name == info.Backend {
					continue
				}
				rows = append(rows, [2]string{"backend " + b.Name, strings.TrimSpace(b.ServerVersion + " storage " + b.StorageDriver)})
			}
			a.out().KeyValues(rows)
			return nil
		},
	}
}

// paintState colors a runtime, agent or access state in a table: green
// while it works, yellow when it waits, red when it failed, dim when it is
// simply not running.
func paintState(st ui.Style, state string) string {
	switch strings.ToUpper(state) {
	case "RUNNING", "READY":
		return st.Green(state)
	case "NEW", "PROVISIONING", "STARTING", "PAUSING", "PAUSED", "STOPPING":
		return st.Yellow(state)
	case "FAILED":
		return st.Red(state)
	case "STOPPED", "NONE", "DISABLED", "ARCHIVED", "DELETED", "-":
		return st.Dim(state)
	}
	return state
}

// renderInfo prints a SandboxInfo as JSON or key/value text.
func (a *app) renderInfo(kind string, info *sandbox.SandboxInfo) error {
	if a.json {
		return cliout.WriteJSON(a.stdout, kind, info)
	}
	u := a.out()
	// Sections (ADR-0030 D7): what the sandbox is, its agent, its access,
	// its workspace; identifiers and diagnostics with -v.
	general := [][2]string{
		{"name", info.Sandbox.Name},
		{"runtime", info.Sandbox.ObservedRuntimeState + " (desired " + info.Sandbox.DesiredRuntimeState + ")"},
		{"image", info.Sandbox.ImageRef},
		{"profile", info.Sandbox.Profile},
		{"network", egressLine(info)},
	}
	if info.TerminalProvider != "" {
		general = append(general, [2]string{"terminal", info.TerminalProvider})
	}
	if vm := vmLine(info); vm != "" {
		general = append(general, [2]string{"vm", vm})
	}
	var agentSec [][2]string
	if info.Agent != nil {
		agentSec = append(agentSec, [2]string{"agent", info.Agent.Adapter + " " + info.Agent.ObservedAgentState}, [2]string{"conversation", conversationLine(info.Agent)})
	}
	if m := startModelLine(info); m != "" {
		agentSec = append(agentSec, [2]string{"start model", m})
	}
	// Managed files of the image the launch noted (T-0026), in path order.
	notes := sandbox.RecordedLaunchNotes(info.Agent).Managed
	paths := make([]string, 0, len(notes))
	for p := range notes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		agentSec = append(agentSec, [2]string{"managed file", p + ": " + notes[p]})
	}
	if info.Terminal != nil && info.Terminal.PaneID != "" {
		agentSec = append(agentSec, [2]string{"agent terminal", info.Terminal.Provider + " " + info.Terminal.Version + " pane " + info.Terminal.PaneID})
	}
	if info.Auth != nil && info.Auth.Status != sandbox.AuthStatusUnmanaged {
		authLine := info.Auth.Status
		if info.Auth.ProfileAlias != "" {
			authLine = info.Auth.ProfileAlias + " (" + info.Auth.Kind + ", " + info.Auth.Source + ")"
		}
		agentSec = append(agentSec, [2]string{"auth profile", authLine})
		if info.Auth.Gateway != "" {
			agentSec = append(agentSec, [2]string{"gateway", info.Auth.Gateway})
		}
		if e := info.Auth.Execution; e != nil {
			agentSec = append(agentSec, [2]string{"agent execution", e.Phase + " (secret generation " + fmt.Sprint(e.SecretGeneration) + ")"})
		}
		if l := info.Auth.Limit; l != nil {
			line := "stopped at a usage limit (" + l.Reason + ")"
			if l.ResetsAt != nil {
				line += ", resets " + l.ResetsAt.Local().Format("Mon 15:04")
			}
			agentSec = append(agentSec, [2]string{"usage limit", line})
		}
	}
	agentSec = append(agentSec, rotationPairs(info.Rotation, time.Now())...)
	if s := info.Setup; s != nil {
		agentSec = append(agentSec, [2]string{"agent setup", setupLine(s)})
		if len(s.HomeConflicts) > 0 {
			agentSec = append(agentSec, [2]string{"setup conflicts", "~/" + strings.Join(s.HomeConflicts, ", ~/") + " (the sandbox's own files stay)"})
		}
	}
	var accessSec [][2]string
	if info.Access != nil {
		access := info.Access.State
		if info.Access.EndpointPort != 0 {
			access += fmt.Sprintf(" (127.0.0.1:%d)", info.Access.EndpointPort)
		}
		accessSec = append(accessSec, [2]string{"access", access}, [2]string{"host key", info.Access.HostKeyFingerprint})
	}
	var workSec [][2]string
	workSec = append(workSec, repoLines(info.Repos)...)
	if info.Task != nil {
		workSec = append(workSec, [2]string{"task", taskLine(info.Task)})
	}
	workSec = append(workSec, sandboxGitIdentityPairs(info.GitIdentity)...)
	workSec = append(workSec, sandboxCommitSigningPairs(info)...)
	var ids [][2]string
	if u.Verbose() {
		ids = append(ids, [2]string{"id", info.Sandbox.ID})
		if info.Run != nil {
			ids = append(ids, [2]string{"run", info.Run.ID}, [2]string{"runtime id", info.Run.RuntimeID})
		}
		if info.Runtime != nil {
			ids = append(ids, [2]string{"observed", string(info.Runtime.State)})
		}
		ids = append(ids, [2]string{"volumes", strings.Join(info.Volumes, ", ")})
	}
	u.Sections([]ui.KVSection{
		{Pairs: general},
		{Title: "agent", Pairs: agentSec},
		{Title: "access", Pairs: accessSec},
		{Title: "workspace", Pairs: workSec},
		{Title: "identifiers", Pairs: ids},
	})
	renderTransfers(a.stdout, u.OutStyle(), info.Transfers)
	for _, w := range info.Warnings {
		u.Note(w)
	}
	return nil
}

// renderTransfers lists what entered and left the sandbox outside git
// (ADR-0016): the daemon keeps the newest records, metadata only.
func renderTransfers(w io.Writer, st ui.Style, transfers []*store.SandboxTransfer) {
	if len(transfers) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", st.Bold(fmt.Sprintf("transfers (last %d, newest first)", len(transfers))))
	rows := make([][]string, 0, len(transfers))
	for _, t := range transfers {
		rows = append(rows, []string{t.Direction, t.RemotePath, t.LocalName, fmt.Sprint(t.Bytes), t.CreatedAt.Local().Format("2006-01-02 15:04:05")})
	}
	ui.Table(w, st, []string{"DIRECTION", "REMOTE PATH", "LOCAL NAME", "BYTES", "WHEN"}, rows, nil)
}

func (a *app) logsCommand() *cobra.Command {
	var limit int64
	cmd := &cobra.Command{
		Use:   "logs" + sandboxRefUse,
		Short: "Show the bounded runtime output of a sandbox",
		Long:  "The runtime's own stdout and stderr, truncated to the byte limit and sanitized: terminal escapes and known secret shapes are replaced. Agent conversation output lives in its terminal pane, not here.",
		Args:  optionalArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			name, err := a.sandboxRef(ctx, args)
			if err != nil {
				return err
			}
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			res, err := core.Logs(ctx, cl.Session, name, limit)
			if err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "logs", res)
			}
			if res.Stdout != "" {
				fmt.Fprint(a.stdout, res.Stdout)
				if !strings.HasSuffix(res.Stdout, "\n") {
					fmt.Fprintln(a.stdout)
				}
			}
			if res.Stderr != "" {
				fmt.Fprintln(a.stdout, a.out().OutStyle().Dim("--- stderr"))
				fmt.Fprint(a.stdout, res.Stderr)
			}
			if res.Stdout == "" && res.Stderr == "" {
				a.out().Info("no runtime output")
			}
			return nil
		},
	}
	cmd.Flags().Int64Var(&limit, "limit", 256<<10, "maximum bytes to read from each stream")
	return cmd
}

func (a *app) statsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Show what each sandbox is allowed and what it currently uses",
		Long:  "Running sandboxes are sampled once; a stopped sandbox shows its budget without a sample. A value the backend does not report is shown as unknown, never as zero usage.",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cl, err := a.connect(ctx)
			if err != nil {
				return err
			}
			defer cl.close()
			var rows []sandbox.SandboxStats
			if err := core.StatsInto(ctx, cl.Session, &rows); err != nil {
				return err
			}
			if a.json {
				return cliout.WriteJSON(a.stdout, "stats", rows)
			}
			if len(rows) == 0 {
				a.out().Info("no sandboxes")
				return nil
			}
			table := make([][]string, 0, len(rows))
			for _, r := range rows {
				cpu, mem, pids := "-", "-", "-"
				if r.Sampled {
					cpu = fmt.Sprintf("%.1f%%", r.CPUPercent)
					mem = humanBytes(r.MemoryBytes)
					pids = fmt.Sprint(r.Pids)
				}
				table = append(table, []string{r.Name, r.Runtime, r.Agent, cpu, mem + " / " + humanBytes(r.MemoryMax), pids + " / " + limitText(r.PidsMax)})
			}
			st := a.out().OutStyle()
			a.out().Table([]string{"NAME", "RUNTIME", "AGENT", "CPU", "MEMORY (used/max)", "PIDS (used/max)"}, table, func(_, col int, cell string) string {
				if col == 1 || col == 2 {
					return paintState(st, cell)
				}
				return cell
			})
			return nil
		},
	}
}

// humanBytes renders a byte count for a table; zero is unknown.
func humanBytes(n int64) string {
	if n <= 0 {
		return "-"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 3; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%ciB", float64(n)/float64(div), "KMGT"[exp])
}

func limitText(n int64) string {
	if n <= 0 {
		return "-"
	}
	return fmt.Sprint(n)
}

// policyModel returns the model recorded in the sandbox policy, empty when
// the agent runs with its own default.
// conversationLine renders the agent's conversation: its ID, or that the
// agent has not recorded one yet (it does so at its first turn, T-0034).
func conversationLine(b *store.AgentBinding) string {
	switch {
	case b.NativeSessionID != "":
		return b.NativeSessionID
	case sandbox.RecordedPendingConversation(b).Since != "":
		return "not recorded yet (the agent records it at its first turn)"
	}
	// No launch has left a conversation: the agent never started, or it
	// was stopped before its first turn and that launch was given up.
	return "none yet (the next start begins one)"
}

// startModelLine renders the model a conversation started with: what the
// last launch recorded (T-0024), else the policy's model for a sandbox whose
// agent has not launched yet.
func startModelLine(info *sandbox.SandboxInfo) string {
	rec := sandbox.RecordedStartModel(info.Agent)
	switch {
	case rec.Model == "":
		return policyModel(info)
	case rec.Source == sandbox.ModelFromProfile:
		return fmt.Sprintf("%s (the gateway route's primary; the configured %s is not in its model map)", rec.Model, rec.Replaced)
	case rec.Resolved != "":
		return fmt.Sprintf("%s (%s through the gateway profile)", rec.Model, rec.Resolved)
	}
	return rec.Model
}

func policyModel(info *sandbox.SandboxInfo) string {
	var pol struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(info.Sandbox.Policy, &pol); err != nil {
		return ""
	}
	return pol.Model
}

// egressLine renders the network policy with the egress mode when a sandbox
// was created in the public mode, so `inspect` shows what the sandbox may
// reach without a second command.
func egressLine(info *sandbox.SandboxInfo) string {
	line := info.Sandbox.Network
	var pol struct {
		Egress      string `json:"egress"`
		EgressPorts []int  `json:"egress_ports"`
	}
	if err := json.Unmarshal(info.Sandbox.Policy, &pol); err == nil && pol.Egress == string(backend.EgressPublic) {
		ports := make([]string, 0, len(pol.EgressPorts))
		for _, p := range pol.EgressPorts {
			ports = append(ports, strconv.Itoa(p))
		}
		line += " (egress public on ports " + strings.Join(ports, ",") + ")"
	}
	return line
}

// olderImageMark follows the name of a sandbox that runs an older image
// than its image reference names now (ADR-0027 D4.1).
const olderImageMark = " *"

// refreshQuietFor is how long the image refresh may fail before `smith
// list` says so; one bad night is the doctor's business only.
const refreshQuietFor = 48 * time.Hour

// listFooter adds at most two lines under the table: the sandboxes on an
// older image, and an image refresh that has not succeeded for two days.
// Both stay out of every other command (ADR-0027 D4.1).
func (a *app) listFooter(ctx context.Context, older int) {
	u := a.out()
	var st controlapi.ImageRefreshStatus
	haveStatus := false
	if cl, err := a.connect(ctx); err == nil {
		st, err = core.ImageStatus(ctx, cl.Session, 10*time.Second)
		haveStatus = err == nil
		cl.close()
	}
	if older > 0 {
		what, them := strconv.Itoa(older)+" sandboxes run", "them when they are idle"
		if older == 1 {
			what, them = "1 sandbox runs", "it when it is idle"
		}
		ref := "their image reference names now"
		if haveStatus && st.Ref != "" {
			ref = st.Ref + " is now"
		}
		u.Note(strings.TrimSpace(olderImageMark) + " " + what + " an older image than " + ref + "; `smith upgrade --all` moves " + them + " (`smith image status` shows what changed)")
	}
	if haveStatus && st.Enabled && st.FailingSince != nil && time.Since(*st.FailingSince) > refreshQuietFor {
		u.Note("the image refresh has been failing since " + st.FailingSince.Local().Format("2006-01-02 15:04") + ": " + st.LastError + " (`smith doctor`, `smith image status`)")
	}
}

// timeCell is a time in a table: relative on a terminal ("2 min ago"), the
// timestamp everywhere else and with -v (ADR-0030 D6).
func (a *app) timeCell(t, now time.Time) string {
	u := a.out()
	if u.StdoutTerminal() && !u.Verbose() {
		return ui.Relative(t, now)
	}
	return t.Local().Format("2006-01-02 15:04")
}

// dateCell is timeCell for columns that print the date alone off a
// terminal (`access key list` ADDED), as they did before ADR-0030 D6: the
// off-terminal output of a listing does not change.
func (a *app) dateCell(t, now time.Time) string {
	u := a.out()
	if u.StdoutTerminal() && !u.Verbose() {
		return ui.Relative(t, now)
	}
	return t.Local().Format("2006-01-02")
}

// vmLine describes a VM sandbox's guest from the labels its backend puts
// on the runtime status (ADR-0037 slice 7): memory, vCPUs, the tools
// generation it shares and the Docker disk's size on the host.
func vmLine(info *sandbox.SandboxInfo) string {
	if info.Sandbox.Backend != backend.BackendQEMU || info.Runtime == nil || info.Runtime.Labels == nil {
		return ""
	}
	l := info.Runtime.Labels
	var parts []string
	if m := l["smith.vm.memory-mib"]; m != "" {
		parts = append(parts, m+" MiB")
	}
	if c := l["smith.vm.cpus"]; c != "" {
		parts = append(parts, c+" vcpu")
	}
	if g := l["smith.vm.tools-generation"]; g != "" {
		parts = append(parts, "tools "+g)
	}
	if d := l["smith.vm.docker-disk-bytes"]; d != "" {
		if n, err := strconv.ParseInt(d, 10, 64); err == nil {
			parts = append(parts, "docker disk "+ui.Bytes(n)+" on the host")
		}
	}
	return strings.Join(parts, ", ")
}
