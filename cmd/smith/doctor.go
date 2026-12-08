package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/spf13/cobra"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/cliout"
	"github.com/darkodemic/smith/internal/cliout/ui"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/doctor"
	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/project"
	"github.com/darkodemic/smith/internal/redact"
	"github.com/darkodemic/smith/internal/remote"
	"github.com/darkodemic/smith/internal/sandbox"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

func (a *app) doctorCommand() *cobra.Command {
	var statePath, lockPath string
	var authOnly, deep bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check the host against Smith's requirements",
		Long: "Every check is PASS, WARN, FAIL or UNSUPPORTED with a remediation. The exit status is precondition_failed (8) when anything FAILs; warnings do not fail.\n" +
			"With --auth the checks cover the auth profiles instead: secret store, credential availability, stale project grants, sandboxes without a binding and launches that need recovery. With --remote NAME the workstation's control channel is checked from this device.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if a.remote != "" && (cmd.Flags().Changed("state") || cmd.Flags().Changed("lock")) {
				// Both name files on the host the doctor runs on; over
				// --remote only the control channel is checked.
				return ops.New(ops.CategoryInvalidInput, "--state and --lock name files on this host and do not apply with --remote"+remoteSourceSuffix(a.remoteSource)).
					WithRemediation("run `smith doctor` on the workstation itself to check its files (with --remote local when a remote applies there too)")
			}
			if authOnly {
				return a.runAuthDoctor(cmd.Context())
			}
			return a.runDoctor(cmd.Context(), statePath, lockPath, deep)
		},
	}
	cmd.Flags().StringVar(&statePath, "state", setup.DefaultStatePath, "setup-state path")
	cmd.Flags().StringVar(&lockPath, "lock", "", "image lock path (default: runtime.image_lock; in a package build the lock the package installs under its data directory when that file is not there)")
	cmd.Flags().BoolVar(&authOnly, "auth", false, "check auth profiles, grants and sandbox bindings through the daemon")
	cmd.Flags().BoolVar(&deep, "deep", false, "also list /etc/claude-code of the configured image in a throwaway container, to catch managed drop-ins Smith does not ship (T-0025)")
	return cmd
}

func (a *app) runDoctor(ctx context.Context, statePath, lockPath string, deep bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if a.remote != "" {
		return a.runRemoteDoctor(ctx)
	}
	if err := paths.Validate(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "this build's install paths are unusable")
	}
	in := doctor.Inputs{DiskUsage: hostfacts.DiskUsageOf, FileExists: fileExists, BinaryVersion: binaryVersion, HashFile: fileSHA256,
		Sysctl: hostfacts.Sysctl, UnitActive: unitActive(ctx), ImageBuilder: imageBuilder}
	if os.Geteuid() == 0 {
		// Only root can list the live table; the doctor then verifies the
		// egress boundary instead of warning that it cannot see it.
		in.NFTList = func(ctx context.Context) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "nft", "list", "table", "inet", "smith_egress").CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		}
	}
	cfg, exists, err := a.loadConfigOrDefault()
	switch {
	case err != nil:
		in.ConfigErr = err
		in.Config = nil
	case exists:
		in.Config = cfg
		in.ConfigBaseline = setup.InstalledConfig(a.configPath, true)
		in.Prober = proberFor(cfg)
		// The operator cannot reach another account's rootless socket, so
		// the daemon's own view is the fallback, and the slice properties
		// are read from systemd rather than restated from the configuration.
		in.DaemonProber = a.daemonProberFor(cfg)
		in.RefreshStatus = a.refreshStatusFor()
		in.DaemonBackends = a.daemonBackendsFor()
		in.ImageStatus = func(ctx context.Context, ref string) (doctor.ImageStatus, error) {
			st, err := a.imageStatus(ctx, ref)
			if err != nil {
				return doctor.ImageStatus{}, err
			}
			return doctor.ImageStatus{Present: st.Present, Digest: st.Digest, Inputs: st.Inputs[images.InputsLabel]}, nil
		}
		in.BuildInputs = a.buildInputsFor(cfg.Runtime.ImageLock)
		in.LegacyInstance = a.legacyInstanceFor()
		in.ManagedSettings = a.managedSettingsFor(deep)
		in.SliceProperties = sliceProperties
		in.DirOwner = dirOwner
		in.LookupGroupID = lookupGroupID
	}
	in.HerdrMachines = herdrDoctor(ctx)
	in.HerdrCoreMachines = herdrCoreDoctor()
	lockFile := lockPath
	if lockFile == "" {
		lockFile = defaultLockPath(cfg)
	}
	if lockFile != "" {
		lock, err := imagelock.Load(lockFile)
		if err != nil {
			in.LockErr = err
		} else {
			in.Lock = lock
		}
	}
	state, err := setup.LoadState(statePath)
	if err != nil {
		in.StateErr = err
	} else {
		in.State = state
	}
	// The probes of the daemons and the builder can take a while; the
	// animated line covers them and gives way to the report.
	t := a.out().Begin("running the doctor checks")
	// Under sudo the operator's own tools (herdr in ~/.local/bin) are not
	// on root's PATH; the collector looks there too.
	opts := hostfacts.Options{}
	if os.Geteuid() == 0 {
		if su := os.Getenv("SUDO_USER"); su != "" {
			if u, lookupErr := user.Lookup(su); lookupErr == nil {
				opts.OperatorHome = u.HomeDir
			}
		}
	}
	facts, err := hostfacts.Default().Collect(ctx, opts)
	if err != nil {
		t.Fail("")
		return ops.Wrap(ops.CategoryInternal, err, "host inspection failed")
	}
	in.Facts = facts
	in.Operator = facts.CurrentUser.Name
	report := doctor.Run(ctx, in)
	t.Discard()
	if a.json {
		if err := cliout.WriteJSON(a.stdout, "doctor", report); err != nil {
			return err
		}
	} else {
		a.renderDoctor(report, facts.Warnings)
	}
	if report.Failed() {
		if a.json {
			// The report already carries every failing check; a second JSON
			// document would break machine consumers.
			return exitCodeError{code: ops.CategoryPrecondition.ExitCode()}
		}
		return ops.New(ops.CategoryPrecondition, "doctor found failing checks").WithRemediation("follow the remediation lines above")
	}
	return nil
}

// renderDoctor prints the report: the checks as a table on stdout, then
// what to do about each warning and failure, marked like its status. The
// tally and the notes of the host inspection go to stderr.
func (a *app) renderDoctor(report doctor.Report, inspection []string) {
	u := a.out()
	st := u.OutStyle()
	rows := make([][]string, 0, len(report.Checks))
	for _, c := range report.Checks {
		rows = append(rows, []string{string(c.Status), c.Title, c.Detail})
	}
	a.out().Table([]string{"STATUS", "CHECK", "DETAIL"}, rows, func(_, col int, cell string) string {
		if col == 0 {
			return paintCheck(st, cell)
		}
		return cell
	})
	heading := false
	for _, c := range report.Checks {
		if (c.Status != doctor.StatusFail && c.Status != doctor.StatusWarn) || c.Remediation == "" {
			continue
		}
		if !heading {
			fmt.Fprintf(a.stdout, "\n%s\n", st.Bold("remediation"))
			heading = true
		}
		mark := st.Symbol(ui.Warning)
		if c.Status == doctor.StatusFail {
			mark = st.Symbol(ui.Failed)
		}
		fmt.Fprintf(a.stdout, "  %s %s: %s\n", mark, redact.Line(c.Title), paintCommands(st, redact.Line(c.Remediation)))
	}
	s := report.Summary()
	tally := ui.OK
	switch {
	case s[doctor.StatusFail] > 0:
		tally = ui.Failed
	case s[doctor.StatusWarn] > 0:
		tally = ui.Warning
	}
	u.Gap()
	u.Step(tally, fmt.Sprintf("%d pass, %d warn, %d fail, %d unsupported", s[doctor.StatusPass], s[doctor.StatusWarn], s[doctor.StatusFail], s[doctor.StatusUnsupported]))
	for _, w := range inspection {
		u.Note("host inspection: " + w)
	}
}

// paintCheck colors the status of a check in a table (doctor, auth
// check): PASS green, WARN yellow, FAIL red, UNSUPPORTED dim.
func paintCheck(st ui.Style, status string) string {
	switch status {
	case "PASS":
		return st.Green(status)
	case "WARN":
		return st.Yellow(status)
	case "FAIL":
		return st.Red(status)
	case "UNSUPPORTED":
		return st.Dim(status)
	}
	return status
}

// paintCommands colors the commands a remediation quotes in backticks; the
// backticks stay, so the text reads the same without color.
func paintCommands(st ui.Style, text string) string {
	parts := strings.Split(text, "`")
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('`')
		}
		if i%2 == 1 && i < len(parts)-1 {
			b.WriteString(st.Cmd(p))
		} else {
			b.WriteString(p)
		}
	}
	return b.String()
}

// defaultLockPath is the lock doctor reads when --lock is not given:
// runtime.image_lock, or, in a package build where that file is not there,
// the copy the smith-host package installs under its data directory
// (ADR-0017 D5), the same default `smith install` uses. A tarball build keeps
// runtime.image_lock even when the file is missing, so the report names the
// configured path instead of quietly reading another file. An explicit
// --lock is never second-guessed.
func defaultLockPath(cfg *config.Config) string {
	path := ""
	if cfg != nil {
		path = cfg.Runtime.ImageLock
	}
	if paths.Package() && (path == "" || !fileExists(path)) {
		return packageLockPath()
	}
	return path
}

// exitCodeError ends the command with a specific exit code after the output
// has already been written in full.
type exitCodeError struct{ code int }

func (e exitCodeError) Error() string { return "exit " + strconv.Itoa(e.code) }

// runRemoteDoctor checks a registered workstation from this device through
// its control channel (handover 19): the local registry, pinned host key,
// transport failures told apart, protocol, role and loopback-only endpoints.
func (a *app) runRemoteDoctor(ctx context.Context) error {
	reg, err := remote.Load(remotesPath())
	if err != nil {
		return err
	}
	r, err := reg.Get(a.remote)
	if err != nil {
		return err
	}
	t := a.out().Begin("checking " + a.remote + " through its control channel")
	report := remote.Doctor(ctx, remote.DoctorInputs{Name: a.remote, Remote: r, ClientVersion: version.Version})
	t.Discard()
	if a.json {
		if err := cliout.WriteJSON(a.stdout, "remote_doctor", report); err != nil {
			return err
		}
	} else {
		rows := make([][]string, 0, len(report.Checks))
		for _, c := range report.Checks {
			rows = append(rows, []string{c.Status, c.Title, c.Detail, c.Remediation})
		}
		st := a.out().OutStyle()
		a.out().Table([]string{"STATUS", "CHECK", "DETAIL", "REMEDIATION"}, rows, paintDoctorRow(st, 3))
	}
	if report.Failed() {
		return ops.New(ops.CategoryPrecondition, "remote doctor found failing checks for "+a.remote).WithRemediation("follow the remediation column")
	}
	return nil
}

// paintDoctorRow colors a doctor table whose first column is the status
// and whose column fix holds the remediation.
func paintDoctorRow(st ui.Style, fix int) func(row, col int, cell string) string {
	return func(_, col int, cell string) string {
		switch col {
		case 0:
			return paintCheck(st, cell)
		case fix:
			return paintCommands(st, cell)
		}
		return cell
	}
}

// authDoctorCheck is one finding of `smith doctor --auth`.
type authDoctorCheck struct {
	Status      string `json:"status"`
	Check       string `json:"check"`
	Subject     string `json:"subject,omitempty"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

// runAuthDoctor validates the auth domain through the daemon (local or
// --remote): every profile's local check, stale or disabled grants, sandboxes
// whose agent consumes credentials without a binding (legacy-unmanaged) and
// launches that a daemon restart left in need of recovery. It never reads
// or prints a credential.
func (a *app) runAuthDoctor(ctx context.Context) error {
	t := a.out().Begin("checking auth profiles, grants and sandbox bindings")
	checks, err := a.authDoctorChecks(ctx)
	if err != nil {
		return t.End(err, "")
	}
	t.Discard()
	if a.json {
		if err := cliout.WriteJSON(a.stdout, "auth_doctor", checks); err != nil {
			return err
		}
	} else {
		table := make([][]string, 0, len(checks))
		for _, c := range checks {
			table = append(table, []string{c.Status, c.Check, c.Subject, c.Detail, c.Remediation})
		}
		st := a.out().OutStyle()
		a.out().Table([]string{"STATUS", "CHECK", "SUBJECT", "DETAIL", "REMEDIATION"}, table, paintDoctorRow(st, 4))
	}
	for _, c := range checks {
		if c.Status == "FAIL" {
			return ops.New(ops.CategoryPrecondition, "auth doctor found failing checks").WithRemediation("follow the remediation column")
		}
	}
	return nil
}

// authDoctorChecks gathers the findings of `smith doctor --auth`.
func (a *app) authDoctorChecks(ctx context.Context) ([]authDoctorCheck, error) {
	cl, err := a.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer cl.close()
	var checks []authDoctorCheck
	add := func(status, check, subject, detail, remediation string) {
		checks = append(checks, authDoctorCheck{Status: status, Check: check, Subject: subject, Detail: detail, Remediation: remediation})
	}
	var profiles []auth.View
	if err := core.ListProfilesInto(ctx, cl.Session, &profiles); err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		add("WARN", "profiles", "", "no auth profiles registered", "register one with `smith auth add ALIAS --type claude-subscription`")
	}
	for _, p := range profiles {
		var results []auth.CheckResult
		if err := cl.call(ctx, controlapi.MethodAuthCheck, controlapi.AuthAliasParams{Alias: p.Alias}, &results, nil, time.Minute); err != nil {
			add("FAIL", "profile", p.Alias, err.Error(), "")
			continue
		}
		worst := "PASS"
		var details []string
		for _, r := range results {
			if r.Status == "FAIL" || (r.Status == "WARN" && worst == "PASS") {
				worst = r.Status
			}
			if r.Status != "PASS" {
				details = append(details, r.Check+": "+r.Detail)
			}
		}
		detail := fmt.Sprintf("%s, secret generation %d in %s store, %d grants, %d bound sandboxes", p.Kind, p.SecretGeneration, p.SecretStore, p.Grants, p.BoundSandboxes)
		if len(details) > 0 {
			detail += "; " + strings.Join(details, "; ")
		}
		remediation := ""
		if worst == "FAIL" {
			remediation = "import the credential again with `smith auth import " + p.Alias + "` or fix the secret store directory"
		}
		add(worst, "profile", p.Alias, detail, remediation)
	}
	var projects []project.View
	if err := core.ListProjectsInto(ctx, cl.Session, &projects); err != nil {
		return nil, err
	}
	if len(projects) == 0 {
		add("WARN", "projects", "", "no trusted projects registered; agents that consume credentials cannot start", "register with `smith project add NAME` and grant profiles with `smith project auth allow`")
	}
	for _, pv := range projects {
		if len(pv.Grants) == 0 {
			add("WARN", "project", pv.Name, "no grants", "grant a profile with `smith project auth allow "+pv.Name+" PROFILE`")
			continue
		}
		stale := 0
		for _, g := range pv.Grants {
			if g.Stale || !g.Enabled {
				stale++
			}
		}
		if stale > 0 {
			add("WARN", "project", pv.Name, fmt.Sprintf("%d of %d grants are stale or point at a disabled or removed profile", stale, len(pv.Grants)), "re-approve with `smith project auth allow` or revoke the grant")
		} else {
			add("PASS", "project", pv.Name, fmt.Sprintf("%d grants current", len(pv.Grants)), "")
		}
	}
	var rows []sandbox.Summary
	if err := core.ListSandboxesInto(ctx, cl.Session, &rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		switch r.Auth {
		case "":
			continue
		case "unconfigured":
			add("WARN", "sandbox", r.Name, "legacy-unmanaged: the agent consumes credentials but no profile is bound", "bind one with `smith agent switch "+r.Name+" --auth-profile ALIAS` (the project must grant it), then `smith agent resume`")
		default:
			var info sandbox.SandboxInfo
			if err := core.InspectSandboxInto(ctx, cl.Session, r.Name, false, &info); err != nil {
				add("FAIL", "sandbox", r.Name, err.Error(), "")
				continue
			}
			if e := info.Auth.Execution; e != nil && e.Phase == sandbox.ExecRecoveryRequired {
				add("FAIL", "sandbox", r.Name, "last launch needs recovery: a running agent could not be attributed to it after a daemon restart", "run `smith agent stop "+r.Name+"` and `smith agent resume "+r.Name+"`")
				continue
			}
			add("PASS", "sandbox", r.Name, "bound to "+r.Auth+" ("+info.Auth.Source+")", "")
		}
	}
	return checks, nil
}

// fileSHA256 hashes a file for the doctor's comparison of the installed
// binaries with the setup manifest.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
