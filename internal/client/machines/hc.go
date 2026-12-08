package machines

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/hcmachines"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/remote"
)

// The herdr-core half of the machine sync (ADR-0038 D8). `smith herdr sync`
// covers both clients: a Herdr TUI sandbox is a saved machine of the local
// herdr (ADR-0028, sync.go), and a herdr-core sandbox a machine of the
// local hc, which the Herdr app shows as well. This half is smaller: a
// machine is added when its sandbox first runs and removed when the
// sandbox is gone, and nothing follows a stop or a start.

// coreRecordFile in the client state directory records the hc machines
// Smith added on this device; ownership goes by it.
const coreRecordFile = "herdr-core-machines.json"

// CoreRecordPath is the path of the record of this device's hc machines.
func CoreRecordPath() string { return client.StatePath(coreRecordFile) }

// HerdrCoreComponentLabel is the image label with the herdr-core version
// the image was built with (images/interactive/Dockerfile).
const HerdrCoreComponentLabel = componentLabelPrefix + "herdr-core"

// LocalHC finds the hc program of this device and its version; ok is false
// without one.
func LocalHC() (cli hcmachines.CLI, version string, ok bool) {
	path, version := LocalHCVersion()
	if path == "" {
		return hcmachines.CLI{}, "", false
	}
	return hcmachines.CLI{Path: path}, version, true
}

// LocalHCVersion finds herdr-core on the PATH, under its own name or as hc,
// and takes only a program that answers --version the way herdr-core does
// ("hc 0.1.21"): another tool may be called hc. Asking for the version
// starts no core.
func LocalHCVersion() (path, version string) {
	for _, name := range []string{"herdr-core", "hc"} {
		p, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, p, "--version").Output()
		cancel()
		if err != nil || !strings.HasPrefix(string(out), "hc ") {
			continue
		}
		if m := versionRE.FindStringSubmatch(string(out)); m != nil {
			return p, m[1]
		}
	}
	return "", ""
}

// LoadCoreRecord reads the record of this device's hc machines.
func LoadCoreRecord() (*hcmachines.Record, string, error) {
	path := CoreRecordPath()
	if path == "" {
		return nil, "", ops.New(ops.CategoryPrecondition, "no home directory to keep the record of the hc machines in")
	}
	rec, err := hcmachines.LoadRecord(path)
	if err != nil {
		return nil, "", ops.Wrap(ops.CategoryBackend, err, "cannot read "+path).
			WithRemediation("fix or remove the file; without it Smith no longer knows which hc machines it added and leaves them all alone")
	}
	return rec, path, nil
}

// SaveCoreRecord writes the record, or removes the file once it holds
// nothing.
func SaveCoreRecord(rec *hcmachines.Record, path string) error {
	if rec.Empty() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ops.Wrap(ops.CategoryBackend, err, "cannot remove "+path)
		}
		return nil
	}
	if err := rec.Save(path); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot write "+path)
	}
	return nil
}

// CoreReport is what one sync did to the machines of the local hc, the
// "herdr_core" member of the "herdr_sync" JSON.
type CoreReport struct {
	// HC is the version of the local herdr-core.
	HC      string              `json:"hc"`
	Applied []hcmachines.Action `json:"applied"`
	// Skipped are running sandboxes the sync did not try to add, with the
	// reason.
	Skipped []Skip        `json:"skipped,omitempty"`
	Failed  []CoreFailure `json:"failed,omitempty"`
	// Machines counts the sandboxes that are machines of Smith's afterwards.
	Machines int `json:"machines"`
	// Foreign are the operator's own machines at a sandbox alias, which the
	// sync leaves alone.
	Foreign []Foreign `json:"foreign,omitempty"`
}

// CoreFailure is a change of the hc machines that failed.
type CoreFailure struct {
	hcmachines.Action
	Error string `json:"error"`
}

// coreHalf is the planned herdr-core half of one sync, between the
// comparison and the changes.
type coreHalf struct {
	cli     hcmachines.CLI
	version string
	rec     *hcmachines.Record
	recPath string
	changed bool
	rep     *CoreReport
	actions []hcmachines.Action
	// remote is the sandbox's herdr-core version per target of an add.
	remote map[string]string
}

// connects reports whether the half is going to reach a sandbox over SSH.
func (h *coreHalf) connects() bool {
	for _, act := range h.actions {
		if act.Kind == hcmachines.Add {
			return true
		}
	}
	return false
}

// planCore compares the herdr-core sandboxes with the machines of the
// local hc. It returns nil without calling hc when there is nothing for
// it: no herdr-core sandbox and no machine of Smith's. That matters
// because any hc call starts the operator's core when none runs.
//
// asked is false for the sync that follows another command, which does not
// try an add again that hc refused for a lasting reason while neither side
// changed.
func planCore(ctx context.Context, s *client.Session, cli hcmachines.CLI, version string, sandboxes []hcmachines.Sandbox, asked bool) (*coreHalf, error) {
	rec, recPath, err := LoadCoreRecord()
	if err != nil {
		return nil, err
	}
	if len(sandboxes) == 0 && len(rec.Machines) == 0 {
		if rec.Prune(nil, nil) {
			if err := SaveCoreRecord(rec, recPath); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	machines, err := cli.List(ctx)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "hc "+version+" cannot list its machines: "+err.Error()).
			WithRemediation("check `hc machine ls --json`")
	}
	h := &coreHalf{cli: cli, version: version, rec: rec, recPath: recPath, remote: map[string]string{},
		rep: &CoreReport{HC: version, Applied: []hcmachines.Action{}}}
	h.changed = rec.Prune(machines, sandboxes)
	for _, m := range hcmachines.Foreign(machines, remote.DefaultAliasPrefix, rec) {
		h.rep.Foreign = append(h.rep.Foreign, Foreign{Label: m.Name, Target: m.Target})
	}
	for _, m := range machines {
		if hcmachines.Owned(m, rec) {
			h.rep.Machines++
		}
	}
	for _, act := range hcmachines.Plan(sandboxes, machines, rec) {
		if act.Kind == hcmachines.Add {
			h.remote[act.Target] = sandboxHerdrCoreVersion(ctx, s, act.Name)
			if reason, declined := rec.DeclinedFor(act.Target, act.Sandbox, version, h.remote[act.Target]); declined && !asked {
				h.rep.Skipped = append(h.rep.Skipped, Skip{Sandbox: act.Name, Reason: "hc refused it before (" + reason + "); `smith herdr sync` tries again"})
				continue
			}
		}
		h.actions = append(h.actions, act)
	}
	return h, nil
}

// apply carries the planned changes out. refreshErr is the failure of the
// managed ssh_config refresh that had to precede the adds; addCtx bounds
// all adds of the sync together, and addTimeout names that bound.
func (h *coreHalf) apply(ctx, addCtx context.Context, refreshErr error, addTimeout time.Duration) error {
	for _, act := range h.actions {
		switch act.Kind {
		case hcmachines.Remove:
			// A machine hc no longer knows is as good as removed.
			var hcErr *hcmachines.Error
			err := h.cli.Remove(ctx, act.Name)
			if errors.As(err, &hcErr) && hcErr.Kind == "machine_unknown" {
				err = nil
			}
			if err != nil {
				h.fail(act, err)
				continue
			}
			h.rec.Remove(act.ID)
			h.changed = true
			h.rep.Machines--
			h.rep.Applied = append(h.rep.Applied, act)
		case hcmachines.Add:
			var m hcmachines.Machine
			err := refreshErr
			switch {
			case err != nil:
			case addCtx.Err() != nil:
				err = ops.New(ops.CategoryTimeout, "not tried: an earlier add of this sync "+AddTimedOut+" "+addTimeout.String())
			default:
				m, err = h.cli.Add(addCtx, act.Target, act.Name)
			}
			if err != nil {
				h.fail(act, err)
				var hcErr *hcmachines.Error
				if errors.As(err, &hcErr) && hcErr.Lasting() {
					h.rec.Decline(act.Target, hcmachines.Declined{Sandbox: act.Sandbox, Local: h.version, Remote: h.remote[act.Target],
						Reason: hcErr.Message, At: time.Now().UTC()})
					h.changed = true
				}
				continue
			}
			act.ID = m.ID
			h.rec.Add(m, act.Sandbox, time.Now())
			h.rec.Allow(act.Target)
			h.changed = true
			h.rep.Machines++
			h.rep.Applied = append(h.rep.Applied, act)
		}
	}
	if h.changed {
		return SaveCoreRecord(h.rec, h.recPath)
	}
	return nil
}

func (h *coreHalf) fail(act hcmachines.Action, err error) {
	msg := ops.Coerce(err).Message
	var hcErr *hcmachines.Error
	if errors.As(err, &hcErr) && hcErr.Hint != "" {
		msg += " (" + hcErr.Hint + ")"
	}
	h.rep.Failed = append(h.rep.Failed, CoreFailure{Action: act, Error: msg})
}

// sandboxHerdrCoreVersion is the herdr-core version of a sandbox's image,
// "" when it is not known.
func sandboxHerdrCoreVersion(ctx context.Context, s *client.Session, name string) string {
	d, err := client.InspectSandbox(ctx, s, name, false)
	if err != nil || d.Runtime == nil {
		return ""
	}
	return strings.TrimPrefix(d.Runtime.Labels[HerdrCoreComponentLabel], "v")
}

// CoreOwned returns the machines of Smith's in the local hc with what
// removing them needs, for `smith herdr off` and the client uninstall. It
// calls hc only when the record holds a machine. As root, without a local
// hc, or when hc cannot list, there is nothing to remove and rec is nil: a
// nil rec does not mean that there is no record.
func (e Env) CoreOwned(ctx context.Context) (cli hcmachines.CLI, machines []hcmachines.Machine, rec *hcmachines.Record, recPath string) {
	if os.Geteuid() == 0 {
		return hcmachines.CLI{}, nil, nil, ""
	}
	cli, _, ok := e.hc()
	if !ok {
		return hcmachines.CLI{}, nil, nil, ""
	}
	rec, recPath, err := LoadCoreRecord()
	if err != nil || len(rec.Machines) == 0 {
		return cli, nil, rec, recPath
	}
	all, err := cli.List(ctx)
	if err != nil {
		return cli, nil, nil, ""
	}
	for _, m := range all {
		if hcmachines.Owned(m, rec) {
			machines = append(machines, m)
		}
	}
	return cli, machines, rec, recPath
}

// RemoveCore forgets every machine of Smith's in the local hc. The
// terminals in the sandboxes keep running.
func RemoveCore(ctx context.Context, cli hcmachines.CLI, machines []hcmachines.Machine, rec *hcmachines.Record) *CoreReport {
	rep := &CoreReport{Applied: []hcmachines.Action{}}
	for _, m := range machines {
		act := hcmachines.Action{Kind: hcmachines.Remove, Name: m.Name, Target: m.Target, ID: m.ID}
		if err := cli.Remove(ctx, m.Name); err != nil {
			rep.Failed = append(rep.Failed, CoreFailure{Action: act, Error: err.Error()})
			rep.Machines++
			continue
		}
		rec.Remove(m.ID)
		rep.Applied = append(rep.Applied, act)
	}
	// The sync is off or the client files go: what hc refused before is no
	// longer worth remembering.
	rec.Declined = nil
	return rep
}

// CoreActionText says what one applied change of the hc machines did.
func CoreActionText(act hcmachines.Action) string {
	switch {
	case act.Kind == hcmachines.Add:
		return "added " + act.Name + " to hc"
	case act.Replaced:
		return "removed " + act.Name + " from hc: its sandbox was created again"
	case act.Kind == hcmachines.Remove:
		return "removed " + act.Name + " from hc"
	}
	return string(act.Kind) + " " + act.Name
}
