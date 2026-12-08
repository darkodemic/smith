package machines

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/herdrmachines"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// Herdr saved machines (ADR-0028). The client keeps the operator's Herdr
// catalog in step with the daemon's sandboxes: after every command that
// changes sandboxes on this device, and on `smith herdr sync`. smithd never
// does, because the catalog belongs to the operator's account on the device
// where their Herdr runs.
//
// The same sync keeps the herdr-core sandboxes as machines of the
// operator's hc (ADR-0038 D8, hc.go); one switch covers both clients.

// switchFile in the client directory holds "off" once the operator turned
// the sync off on this device; without it the sync is on (ADR-0028 D5).
const switchFile = "herdr-machines"

// recordFile in the client state directory records the machines Smith
// added on this device; ownership goes by it, not by the alias prefix
// (ADR-0028 D2, amendment of 2026-10-24).
const recordFile = "herdr-machines.json"

// RecordPath is the path of the record of this device's Herdr machines, in
// the client's state directory.
func RecordPath() string { return client.StatePath(recordFile) }

// LoadRecord reads the record of this device's Smith machines. A device
// without one adopts the machines the alias rule owned, once, and returns
// them as adopted.
func LoadRecord(profiles []herdrmachines.Profile) (rec *herdrmachines.Record, path string, adopted []herdrmachines.Profile, err error) {
	path = RecordPath()
	if path == "" {
		return nil, "", nil, ops.New(ops.CategoryPrecondition, "no home directory to keep the record of the Herdr machines in")
	}
	rec, exists, err := herdrmachines.LoadRecord(path)
	if err != nil {
		return nil, "", nil, ops.Wrap(ops.CategoryBackend, err, "cannot read "+path).
			WithRemediation("fix or remove the file; without it the next sync takes over the machines under the " + remote.DefaultAliasPrefix + " alias prefix again")
	}
	if !exists {
		adopted = rec.Adopt(profiles, remote.DefaultAliasPrefix, time.Now())
		if err := SaveRecord(rec, path); err != nil {
			return nil, "", nil, err
		}
	}
	return rec, path, adopted, nil
}

// SaveRecord writes the record of this device's Herdr machines.
func SaveRecord(rec *herdrmachines.Record, path string) error {
	if err := rec.Save(path); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+path)
	}
	return nil
}

// AutoAddTimeout bounds all adds of the sync that follows another command
// together: an add connects to the sandbox over SSH, and an SSH agent that
// waits for an approval (for one, after it locked) would otherwise hold
// that command for a minute per sandbox to add, again on every command
// (T-0013). It still leaves time to approve the prompt. A sync the person
// asked for keeps a minute per add (an add timeout of zero).
const AutoAddTimeout = 15 * time.Second

// AddTimedOut marks the failure of an add that ran out of time, the one an
// SSH agent waiting for an approval causes. A front end that explains the
// failure looks for it in the failure's text.
const AddTimedOut = "did not finish within"

var versionRE = regexp.MustCompile(`\b(\d+\.\d+\.\d+)\b`)

// LocalHerdr finds the herdr program of this device and its version; ok is
// false without one.
func LocalHerdr() (cli herdrmachines.CLI, version string, ok bool) {
	path, version := LocalHerdrVersion()
	if path == "" {
		return herdrmachines.CLI{}, "", false
	}
	return herdrmachines.CLI{Path: path}, version, true
}

// LocalHerdrVersion is the path of the local herdr and the version it
// reports; the path is empty without one, the version when it cannot be
// read.
func LocalHerdrVersion() (path, version string) {
	p, err := exec.LookPath("herdr")
	if err != nil {
		return "", ""
	}
	// A herdr that hangs must not hold the command that only asked for its
	// version; every other call to it is bounded as well.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p, "--version").Output()
	if err != nil {
		return p, ""
	}
	if m := versionRE.FindStringSubmatch(string(out)); m != nil {
		return p, m[1]
	}
	return p, ""
}

func switchPath() (string, error) {
	dir, err := client.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, switchFile), nil
}

// SwitchPath is the file that holds this device's choice about the sync.
func SwitchPath() (string, error) { return switchPath() }

// On reports this device's choice. A missing or unreadable switch file
// means on.
func On() bool {
	p, err := switchPath()
	if err != nil {
		return true
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(data)) != "off"
}

// SetOn records this device's choice about the sync.
func SetOn(on bool) error {
	p, err := switchPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(p))
	}
	value := "off\n"
	if on {
		value = "on\n"
	}
	if err := atomicfile.Write(p, []byte(value), 0o600); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+p)
	}
	return nil
}

// Env is what a sync needs from its caller besides the session: the remote
// in effect and how the local clients are found. The zero value is a sync
// against the local daemon with the clients found on PATH.
type Env struct {
	// Remote is the name of the remote in effect; empty for the local
	// daemon. The managed ssh_config is written for it.
	Remote string
	// Herdr and HC find the local herdr and hc; nil means LocalHerdr and
	// LocalHC. Tests replace them, so that no test reaches the operator's
	// own clients.
	Herdr func() (cli herdrmachines.CLI, version string, ok bool)
	HC    func() (cli hcmachines.CLI, version string, ok bool)
}

func (e Env) herdr() (herdrmachines.CLI, string, bool) {
	if e.Herdr != nil {
		return e.Herdr()
	}
	return LocalHerdr()
}

func (e Env) hc() (hcmachines.CLI, string, bool) {
	if e.HC != nil {
		return e.HC()
	}
	return LocalHC()
}

// HerdrLocal finds the operator's herdr and its saved machines. It refuses
// root, whose Herdr is not the operator's.
func (e Env) HerdrLocal(ctx context.Context) (herdrmachines.CLI, string, []herdrmachines.Profile, error) {
	if os.Geteuid() == 0 {
		return herdrmachines.CLI{}, "", nil, ops.New(ops.CategoryPrecondition, "the Herdr machines belong to the operator's account, not to root").
			WithRemediation("run the command as the operator")
	}
	cli, version, ok := e.herdr()
	if !ok {
		return herdrmachines.CLI{}, "", nil, ops.New(ops.CategoryPrecondition, "herdr is not installed on this device").
			WithRemediation("install Herdr (`smith install --herdr=yes`) for the native client and the saved machines")
	}
	profiles, err := cli.List(ctx)
	if err != nil {
		return herdrmachines.CLI{}, "", nil, ops.Wrap(ops.CategoryPrecondition, err, "herdr "+version+" cannot list its saved machines: "+err.Error()).
			WithRemediation("check `herdr machine list --json`; saved machines need Herdr 0.9 or newer (`herdr update`)")
	}
	return cli, version, profiles, nil
}

// RequireInclude checks that the clients can resolve the sandbox aliases:
// they read ~/.ssh/config themselves, which must include the managed file.
func RequireInclude() error {
	conf, err := remote.ExpandHome(remote.DefaultConfigFile)
	if err != nil || !IncludesManagedConfig(conf) {
		return ops.New(ops.CategoryPrecondition, "~/.ssh/config does not include "+remote.DefaultConfigFile+", so Herdr cannot resolve the sandbox aliases").
			WithRemediation("run `smith install --client`, or add `Include " + remote.DefaultConfigFile + "` at the top of ~/.ssh/config")
	}
	return nil
}

// staleAliases reports whether the managed ssh_config the clients read
// names a sandbox alias that the descriptors no longer have: the sandbox
// stopped or is gone. A file that is missing or unreadable has nothing
// stale.
func staleAliases(desc controlapi.AccessDescribeResult) bool {
	path, err := remote.ExpandHome(remote.DefaultConfigFile)
	if err != nil {
		return false
	}
	text, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	running := map[string]bool{remote.DefaultGatewayAlias: true}
	for _, s := range desc.Sandboxes {
		if s.Port != 0 {
			running[remote.SandboxAlias(remote.DefaultAliasPrefix, s.Name)] = true
		}
	}
	for _, line := range strings.Split(string(text), "\n") {
		alias, ok := strings.CutPrefix(line, "Host ")
		if ok && strings.HasPrefix(alias, remote.DefaultAliasPrefix) && !running[strings.TrimSpace(alias)] {
			return true
		}
	}
	return false
}

// UsesFile reports whether the managed ssh_config a command wrote with
// these flags is the one the clients read, under the aliases the sync
// saves: the default file, which the Include names, with the default
// prefix.
func UsesFile(f ExportFlags) bool {
	if f.AliasPrefix != remote.DefaultAliasPrefix {
		return false
	}
	written, err1 := remote.ExpandHome(f.ConfigFile)
	want, err2 := remote.ExpandHome(remote.DefaultConfigFile)
	return err1 == nil && err2 == nil && filepath.Clean(written) == filepath.Clean(want)
}

// Report is what one sync did, the JSON data of `smith herdr` (kind
// "herdr_sync").
type Report struct {
	// Herdr is the version of the local herdr, empty without one.
	Herdr   string                 `json:"herdr"`
	Applied []herdrmachines.Action `json:"applied"`
	// Skipped are running sandboxes the sync did not add, with the reason.
	Skipped []Skip    `json:"skipped,omitempty"`
	Failed  []Failure `json:"failed,omitempty"`
	// Machines counts the sandboxes saved as Herdr machines afterwards.
	Machines int `json:"machines"`
	// Adopted are the labels of the machines the first sync with a record
	// took over by the alias rule (ADR-0028 D2, amendment of 2026-10-24).
	Adopted []string `json:"adopted,omitempty"`
	// Foreign are the operator's own machines under a sandbox alias name,
	// which the sync leaves alone.
	Foreign []Foreign `json:"foreign,omitempty"`
	// Core is the herdr-core half: the machines of the local hc (ADR-0038
	// D8). Absent when this device has no hc, or nothing for it.
	Core *CoreReport `json:"herdr_core,omitempty"`
	// Problems are the halves that did not run, with the reason.
	Problems []Problem `json:"problems,omitempty"`
	// TUI is true when the Herdr TUI half ran.
	TUI bool `json:"-"`
	// Retry is the command that tries a failed change again.
	Retry string `json:"-"`
}

// Foreign is a machine under a sandbox alias name that Smith did not add.
type Foreign struct {
	Label  string `json:"label"`
	Target string `json:"target"`
}

// Skip is a running sandbox the sync did not add, with the reason.
type Skip struct {
	Sandbox string `json:"sandbox"`
	Reason  string `json:"reason"`
}

// Failure is a change of the Herdr catalog that failed.
type Failure struct {
	herdrmachines.Action
	Error string `json:"error"`
}

// Problem is a half of the sync that did not run: its client is not
// installed here while sandboxes of its kind run (Missing), or the client
// failed before anything was compared.
type Problem struct {
	// Client is "herdr" or "hc".
	Client string `json:"client"`
	// Missing is true when the client is simply not installed on this
	// device, which is the operator's choice and not a failure.
	Missing     bool   `json:"missing,omitempty"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

// ProblemOf turns the error of one client's half into a Problem.
func ProblemOf(client string, err error) Problem {
	e := ops.Coerce(err)
	return Problem{Client: client, Message: e.Message, Remediation: e.Remediation}
}

// Sync brings the machines of the operator's clients in step with the
// daemon's sandboxes and reports what it did: the saved machines of the
// local herdr for the Herdr TUI sandboxes (ADR-0028 D3), and the machines
// of the local hc for the herdr-core ones (ADR-0038 D8). A client that is
// not installed leaves its half out; with neither there is nothing to sync.
//
// written is the export choice of a command that has just written the
// managed ssh_config itself (attach, ssh, ssh-config, remote sync); the
// sync then leaves that file as the operator asked for it. Without one the
// sync refreshes the file with the defaults before a client connects to a
// sandbox, as `smith attach` without flags does.
//
// addTimeout, when set, bounds all adds of this sync together, the rest
// being reported as not tried; zero, which is what a sync the person asked
// for passes, gives each add the client's own minute.
func (e Env) Sync(ctx context.Context, s *client.Session, written *ExportFlags, addTimeout time.Duration) (*Report, error) {
	p, err := e.Prepare(ctx, written, addTimeout)
	if err != nil {
		return nil, err
	}
	return p.Run(ctx, s)
}

// Pending is a sync whose local half is settled: the clients were found,
// the Include is there and the record is read. Run does the rest against
// the daemon.
type Pending struct {
	env        Env
	written    *ExportFlags
	addTimeout time.Duration
	rep        *Report
	haveTUI    bool
	haveCore   bool
	tuiMissing bool
	cli        herdrmachines.CLI
	version    string
	profiles   []herdrmachines.Profile
	coreCLI    hcmachines.CLI
	coreVer    string
	rec        *herdrmachines.Record
	recPath    string
	adopted    []herdrmachines.Profile
}

// Prepare is the part of Sync that needs no daemon: it refuses a device
// without a client, root, and a ~/.ssh/config without the Include, and
// reads the record. A front end that opens its connection only for the
// sync prepares first, so that these refusals come before any dial.
//
// It is not free of effects: on a device that has no record yet, reading
// it adopts the machines the alias rule owned and writes the record. The
// adoption is reported by Run; a front end that prepares and then cannot
// connect has adopted without that report.
func (e Env) Prepare(ctx context.Context, written *ExportFlags, addTimeout time.Duration) (*Pending, error) {
	if written != nil && !UsesFile(*written) {
		return nil, ops.New(ops.CategoryPrecondition, "the aliases were written with another --config-file or --alias-prefix than the "+
			remote.DefaultConfigFile+" and "+remote.DefaultAliasPrefix+" that Herdr resolves")
	}
	rep := &Report{Applied: []herdrmachines.Action{}, Retry: "smith herdr sync"}
	_, _, haveTUI := e.herdr()
	coreCLI, coreVersion, haveCore := e.hc()
	var cli herdrmachines.CLI
	var version string
	var profiles []herdrmachines.Profile
	if haveTUI || !haveCore {
		// Without either client this is the refusal that names what to
		// install; HerdrLocal also refuses root.
		var err error
		cli, version, profiles, err = e.HerdrLocal(ctx)
		switch {
		case err != nil && !haveCore:
			return nil, err
		case err != nil:
			// The herdr-core half still runs.
			rep.Problems = append(rep.Problems, ProblemOf("herdr", err))
			haveTUI = false
		}
	} else if os.Geteuid() == 0 {
		return nil, ops.New(ops.CategoryPrecondition, "the hc machines belong to the operator's account, not to root").
			WithRemediation("run the command as the operator")
	}
	tuiMissing := !haveTUI && len(rep.Problems) == 0
	if err := RequireInclude(); err != nil {
		return nil, err
	}
	var rec *herdrmachines.Record
	var recPath string
	var adopted []herdrmachines.Profile
	if haveTUI {
		var err error
		if rec, recPath, adopted, err = LoadRecord(profiles); err != nil {
			return nil, err
		}
	}
	return &Pending{env: e, written: written, addTimeout: addTimeout, rep: rep, haveTUI: haveTUI, haveCore: haveCore, tuiMissing: tuiMissing,
		cli: cli, version: version, profiles: profiles, coreCLI: coreCLI, coreVer: coreVersion, rec: rec, recPath: recPath, adopted: adopted}, nil
}

// Run carries a prepared sync out against the daemon of s.
func (p *Pending) Run(ctx context.Context, s *client.Session) (*Report, error) {
	e, written, addTimeout, rep := p.env, p.written, p.addTimeout, p.rep
	asked := addTimeout == 0
	haveTUI, haveCore, tuiMissing := p.haveTUI, p.haveCore, p.tuiMissing
	cli, version, profiles := p.cli, p.version, p.profiles
	coreCLI, coreVersion := p.coreCLI, p.coreVer
	rec, recPath, adopted := p.rec, p.recPath, p.adopted
	var desc controlapi.AccessDescribeResult
	if err := s.Call(ctx, controlapi.MethodAccessDescribe, nil, &desc, nil, time.Minute); err != nil {
		return nil, err
	}
	rows, err := client.ListSandboxes(ctx, s)
	if err != nil {
		return nil, err
	}
	// The descriptor says running when SSH access is ready, which a paused
	// runtime still is; the list has the runtime's own state.
	byName := make(map[string]client.Sandbox, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	prefix := remote.DefaultAliasPrefix
	var sandboxes []herdrmachines.Sandbox
	var coreSandboxes []hcmachines.Sandbox
	tuiRunning, coreRunning := 0, 0
	for _, d := range desc.Sandboxes {
		row := byName[d.Name]
		running := d.Running && d.Port != 0 && row.Runtime == RuntimeRunning
		target := remote.SandboxAlias(prefix, d.Name)
		// A herdr-core sandbox runs no Herdr TUI server and the other way
		// round, so each sandbox is a machine of one client only.
		if row.Terminal == config.TerminalHerdrCore {
			coreSandboxes = append(coreSandboxes, hcmachines.Sandbox{Name: d.Name, ID: row.ID, Target: target, Running: running})
			if running {
				coreRunning++
			}
			continue
		}
		sandboxes = append(sandboxes, herdrmachines.Sandbox{Name: d.Name, Target: target, Running: running})
		if running {
			tuiRunning++
		}
	}
	if tuiMissing && tuiRunning > 0 {
		rep.Problems = append(rep.Problems, Problem{Client: "herdr", Missing: true,
			Message:     fmt.Sprintf("%d running Herdr TUI %s not shown on this device: herdr is not installed here", tuiRunning, plural(tuiRunning, "sandbox is", "sandboxes are")),
			Remediation: "`smith install --herdr=yes` installs the client; `smith attach NAME` works without it"})
	}
	if !haveCore && coreRunning > 0 {
		rep.Problems = append(rep.Problems, Problem{Client: "hc", Missing: true,
			Message:     fmt.Sprintf("%d running herdr-core %s not shown on this device: hc is not installed here", coreRunning, plural(coreRunning, "sandbox is", "sandboxes are")),
			Remediation: "install herdr-core (or the Herdr app) on this device; `smith attach NAME` works without it"})
	}

	var actions []herdrmachines.Action
	connects := false
	before := make(map[string]bool, len(profiles))
	if haveTUI {
		rep.TUI, rep.Herdr = true, version
		for _, p := range adopted {
			rep.Adopted = append(rep.Adopted, p.Label)
		}
		for _, p := range herdrmachines.Foreign(profiles, prefix, rec) {
			rep.Foreign = append(rep.Foreign, Foreign{Label: p.Label, Target: p.Target})
		}
		for _, p := range profiles {
			before[p.ID] = true
			if herdrmachines.Owned(p, rec) {
				rep.Machines++
			}
		}
		for _, act := range herdrmachines.Plan(sandboxes, profiles, rec) {
			if act.Kind == herdrmachines.Add {
				if ok, reason := herdrmachines.AddAllowed(version, sandboxHerdrVersion(ctx, s, act.Label)); !ok {
					rep.Skipped = append(rep.Skipped, Skip{Sandbox: act.Label, Reason: reason})
					continue
				}
			}
			connects = connects || act.Kind == herdrmachines.Add || act.Kind == herdrmachines.Enable
			actions = append(actions, act)
		}
	}
	var half *coreHalf
	if haveCore {
		var err error
		if half, err = planCore(ctx, s, coreCLI, coreVersion, coreSandboxes, asked); err != nil {
			rep.Problems = append(rep.Problems, ProblemOf("hc", err))
		}
		if half != nil {
			rep.Core = half.rep
			connects = connects || half.connects()
		}
	}
	// Both clients resolve the aliases through ~/.ssh/config, so a sandbox
	// that just started must have its alias in the managed file first. The
	// file is also written again when it still names a sandbox that no
	// longer runs, so a stop or a purge does not leave its alias behind;
	// a failure of that write only matters to an add.
	var refreshErr error
	if written == nil && (connects || staleAliases(desc)) {
		_, refreshErr = WriteClientConfig(e.Remote, desc, DefaultExportFlags())
	}
	addCtx := ctx
	if addTimeout > 0 {
		var cancel context.CancelFunc
		addCtx, cancel = context.WithTimeout(ctx, addTimeout)
		defer cancel()
	}
	addedTargets := map[string]bool{}
	recChanged := false
	for _, act := range actions {
		err := refreshErr
		switch {
		case act.Kind == herdrmachines.Add && err == nil && addCtx.Err() != nil:
			err = ops.New(ops.CategoryTimeout, "not tried: an earlier add of this sync "+AddTimedOut+" "+addTimeout.String())
		case act.Kind == herdrmachines.Add && err == nil:
			err = cli.Apply(addCtx, act)
		case err == nil || act.Kind == herdrmachines.Disable || act.Kind == herdrmachines.Remove:
			err = cli.Apply(ctx, act)
		}
		if err != nil {
			rep.Failed = append(rep.Failed, Failure{Action: act, Error: ops.Coerce(err).Message})
			continue
		}
		rep.Applied = append(rep.Applied, act)
		switch act.Kind {
		case herdrmachines.Add:
			rep.Machines++
			addedTargets[act.Target] = true
		case herdrmachines.Remove:
			rep.Machines--
			rec.Remove(act.ID)
			recChanged = true
		}
	}
	// Herdr assigns the id of a new machine itself, so the catalog is read
	// again and the machines that appeared at the added targets are
	// recorded as Smith's.
	if len(addedTargets) > 0 {
		after, err := cli.List(ctx)
		if err != nil {
			rep.Failed = append(rep.Failed, Failure{Action: herdrmachines.Action{Kind: "record"}, Error: "the catalog could not be read after the add: " + err.Error()})
		}
		for _, p := range after {
			if !before[p.ID] && addedTargets[p.Target] && !rec.Has(p.ID) {
				rec.Add(p.ID, p.Target, p.Label, time.Now())
				recChanged = true
			}
		}
	}
	if recChanged {
		if err := SaveRecord(rec, recPath); err != nil {
			return nil, err
		}
	}
	if half != nil {
		if err := half.apply(ctx, addCtx, refreshErr, addTimeout); err != nil {
			return nil, err
		}
	}
	return rep, nil
}

// RuntimeRunning is the runtime state of a sandbox that runs, as the list
// carries it (sandbox.RuntimeRunning; the client does not link that
// package, and a test holds the two equal).
const RuntimeRunning = "RUNNING"

// componentLabelPrefix is the prefix of the image labels that carry the
// version a component was built into the image with
// (imagerefresh.LabelComponentPrefix; the client does not link that
// package, and a test holds the two equal).
const componentLabelPrefix = "smith.component."

// HerdrComponentLabel is the image label with the Herdr version the image
// was built with (images/interactive/Dockerfile); a container carries the
// labels of its image.
const HerdrComponentLabel = componentLabelPrefix + "herdr"

// sandboxHerdrVersion is the Herdr version of a sandbox's server, "" when
// it is not known.
func sandboxHerdrVersion(ctx context.Context, s *client.Session, name string) string {
	d, err := client.InspectSandbox(ctx, s, name, false)
	if err != nil {
		return ""
	}
	terminal := ""
	if d.Terminal != nil {
		terminal = d.Terminal.Version
	}
	var labels map[string]string
	if d.Runtime != nil {
		labels = d.Runtime.Labels
	}
	return HerdrVersion(labels, d.Runtime != nil, d.Terminal != nil, terminal)
}

// HerdrVersion is the Herdr version of a sandbox's server from what an
// inspect says. The runtime's image label names the binary the server
// runs, also for a sandbox started without its agent and after an upgrade;
// the version the agent's launch recorded is the fallback.
func HerdrVersion(runtimeLabels map[string]string, haveRuntime, haveTerminal bool, terminalVersion string) string {
	if haveRuntime {
		if v := strings.TrimPrefix(runtimeLabels[HerdrComponentLabel], "v"); v != "" {
			return v
		}
	}
	if haveTerminal {
		return terminalVersion
	}
	return ""
}

// Syncs reports whether a lifecycle method changes whether a sandbox runs,
// which is what its machine follows; the agent's own stop and resume do
// not.
func Syncs(method string) bool {
	switch method {
	case controlapi.MethodSandboxStart, controlapi.MethodSandboxStop, controlapi.MethodSandboxResume,
		controlapi.MethodSandboxPause, controlapi.MethodSandboxUnpause:
		return true
	}
	return false
}

// RemoveHerdr deletes every Smith machine from the local Herdr, for
// `smith herdr off` and the client uninstall (ADR-0028 D7, D8); retry is
// the command that tries a failed removal again.
func RemoveHerdr(ctx context.Context, cli herdrmachines.CLI, profiles []herdrmachines.Profile, rec *herdrmachines.Record, retry string) *Report {
	rep := &Report{Applied: []herdrmachines.Action{}, Retry: retry}
	for _, p := range profiles {
		if !herdrmachines.Owned(p, rec) {
			continue
		}
		act := herdrmachines.Action{Kind: herdrmachines.Remove, Label: p.Label, Target: p.Target, ID: p.ID}
		if err := cli.Apply(ctx, act); err != nil {
			rep.Failed = append(rep.Failed, Failure{Action: act, Error: err.Error()})
			rep.Machines++
			continue
		}
		rec.Remove(p.ID)
		rep.Applied = append(rep.Applied, act)
	}
	return rep
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ActionText says what one applied change of the Herdr catalog did.
func ActionText(act herdrmachines.Action) string {
	switch act.Kind {
	case herdrmachines.Add:
		return "added " + act.Label + " to Herdr"
	case herdrmachines.Enable:
		return "enabled " + act.Label + " in Herdr"
	case herdrmachines.Disable:
		return "disabled " + act.Label + " in Herdr while it does not run"
	case herdrmachines.Remove:
		if act.Duplicate {
			return "removed a duplicate Herdr machine of " + act.Label
		}
		return "removed " + act.Label + " from Herdr"
	}
	return string(act.Kind) + " " + act.Label
}
