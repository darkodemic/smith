package services

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// The daemon's own maintenance from the Host screen: what no sandbox
// refers to any more and its removal, the comparison of the registry with
// the backend, and the refresh of the sandbox image. All of it is the
// daemon's work; nothing here reads or writes a file of this device.

// UnreferencedRow is one resource of Smith's that no live sandbox refers
// to. Kind is runtime, helper, volume, port-lease, image, guest-image,
// tools-generation or docker-disk.
type UnreferencedRow struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Sandbox string `json:"sandbox"`
	Backend string `json:"backend"`
	Reason  string `json:"reason"`
	// Removed and Problem are set after a removal: whether the item went,
	// and why it did not.
	Removed bool   `json:"removed"`
	Problem string `json:"problem" redact:"secrets"`
}

// UnreferencedView is what a collection would remove, or after one what it
// did. Kept are the images that were seen and left, each with its reason.
type UnreferencedView struct {
	Items    []UnreferencedRow `json:"items"`
	Kept     []UnreferencedRow `json:"kept"`
	Warnings []string          `json:"warnings" redact:"secrets"`
	// Applied is true for the result of a removal; Declined when the
	// person said no to it.
	Applied  bool `json:"applied"`
	Declined bool `json:"declined"`
}

func unreferencedRows(items []client.GCItem) []UnreferencedRow {
	out := make([]UnreferencedRow, 0, len(items))
	for _, it := range items {
		out = append(out, UnreferencedRow{Kind: it.Kind, Name: it.Name, Sandbox: it.SandboxID, Backend: it.Backend, Reason: it.Reason, Removed: it.Removed, Problem: it.Error})
	}
	return out
}

func unreferencedView(r *client.GCReport) UnreferencedView {
	return UnreferencedView{Items: unreferencedRows(r.Items), Kept: unreferencedRows(r.Kept), Warnings: list(r.Warnings), Applied: r.Applied}
}

// Unreferenced lists the resources no live sandbox refers to. Nothing is
// removed.
func (h *Host) Unreferenced() (UnreferencedView, error) {
	return withTimeout(h.core, upkeepTimeout, func(ctx context.Context, s *client.Session) (UnreferencedView, error) {
		r, err := client.CollectGarbage(ctx, s, false)
		if err != nil {
			return UnreferencedView{}, err
		}
		return unreferencedView(r), nil
	})
}

// heldForRewrite is why a sandbox stays held after a removal the
// application stopped waiting for.
const heldForRewrite = "a removal that did not finish in the time this application waits may still be rewriting its disk; it is held until the application is restarted"

// rewrite runs a removal with the sandboxes whose disk it rewrites held,
// all of them or none: one that something works on now stops it.
//
// When the removal ends without the daemon's answer (removalOver), the
// daemon goes on with it, and nothing it offers says when it is done: a
// collection is no operation that can be asked about, and its list names
// the disk of every stopped VM sandbox whether or not it was compacted. A
// sandbox started under the rewrite loses what it writes, so the
// sandboxes then stay held for the rest of this run of the application,
// with the reason said to whoever acts on one. Otherwise they are let go
// when the removal ends, however it ends.
func (h *Host) rewrite(disks []string, apply func() (*client.GCReport, error)) (*client.GCReport, error) {
	for i, name := range disks {
		if !h.core.claim(name) {
			for _, taken := range disks[:i] {
				h.core.release(taken)
			}
			problem := ops.New(ops.CategoryConflict, "another action on "+name+" is still running, and its disk would be rewritten; nothing was removed").
				WithRemediation("wait for it to end")
			if why := h.core.heldWhy(name); why != "" {
				problem = ops.New(ops.CategoryConflict, name+" is held, and its disk would be rewritten; nothing was removed: "+why)
			}
			return nil, problem
		}
	}
	r, err := apply()
	if !removalOver(err) {
		if len(disks) == 0 {
			return nil, ops.New(ops.CategoryBackend, "the removal did not finish in the time this application waits; the daemon may still be at it").
				WithRemediation("read the list again in a while, and do not repeat the removal before it is done")
		}
		for _, name := range disks {
			h.core.keep(name, heldForRewrite)
		}
		return nil, ops.New(ops.CategoryBackend, "the removal did not finish in the time this application waits; the daemon may still be rewriting the disk of "+listed(disks)).
			WithRemediation("this application starts none of them until it is restarted; do not start them from a terminal before the daemon is done, which its log says")
	}
	for _, name := range disks {
		h.core.release(name)
	}
	return r, err
}

// removalOver reports whether a removal is known to be over: the daemon
// answered, with a result or with an error it sent itself (ops.IsAnswer),
// whatever that error's category. Any other end of the call says nothing
// about the daemon: the application's own time ran out, the call's time
// for a daemon that says nothing ran out (a collection reports no
// progress, and that time is the shorter one), the connection failed,
// however the transport names it (over SSH a lost connection can come
// back as a refusal of the remote, by what ssh printed), or the answer
// could not be read. The daemon goes on with a removal whose caller is
// gone.
//
// A request that never left this process (control.ErrNotSent) started
// nothing, and is over as well.
func removalOver(err error) bool {
	return err == nil || ops.IsAnswer(err) || errors.Is(err, control.ErrNotSent)
}

// gcDisk is the one kind of a collection that removes nothing: the disk of
// a stopped VM sandbox that still exists, which the daemon rewrites in
// place to give back the room it no longer uses.
const gcDisk = "docker-disk"

// gcKinds is the order the kinds a collection removes are named in, with
// what each is called in a sentence.
var gcKinds = []struct{ kind, one, many string }{
	{"volume", "volume", "volumes"},
	{"runtime", "runtime", "runtimes"},
	{"helper", "helper container", "helper containers"},
	{"image", "image", "images"},
	{"guest-image", "guest image", "guest images"},
	{"tools-generation", "tools generation", "tools generations"},
	{"port-lease", "port lease", "port leases"},
}

// gcWords says what a collection removes, by kind, with the names.
func gcWords(items []client.GCItem) string {
	by := map[string][]string{}
	for _, it := range items {
		if it.Kind != gcDisk {
			by[it.Kind] = append(by[it.Kind], it.Name)
		}
	}
	var parts []string
	for _, k := range gcKinds {
		names := by[k.kind]
		delete(by, k.kind)
		if len(names) == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%d %s (%s)", len(names), countOf(len(names), k.one, k.many), listed(names)))
	}
	// A kind this build does not know is named as the daemon names it.
	other := make([]string, 0, len(by))
	for kind := range by {
		other = append(other, kind)
	}
	sort.Strings(other)
	for _, kind := range other {
		parts = append(parts, fmt.Sprintf("%d of the kind %s (%s)", len(by[kind]), kind, listed(by[kind])))
	}
	return strings.Join(parts, "; ")
}

func gcKey(it client.GCItem) string { return it.Kind + "\x00" + it.Name + "\x00" + it.SandboxID }

// collectQuestion words the question of a removal and names the sandboxes
// whose disk it rewrites. names maps the ids of the registry's sandboxes
// to their names.
func collectQuestion(where string, items []client.GCItem, names map[string]string) (Confirmation, []string) {
	var disks []string
	volumes, removed := 0, 0
	for _, it := range items {
		switch it.Kind {
		case "volume":
			volumes++
			removed++
		case gcDisk:
			name := names[it.SandboxID]
			if name == "" {
				name = it.SandboxID
			}
			disks = append(disks, name)
		default:
			removed++
		}
	}
	sort.Strings(disks)
	q := Confirmation{Accept: "Remove"}
	q.Message = "On " + where + ": "
	switch {
	case removed > 0:
		q.Title = "Remove " + fmt.Sprint(removed) + " unreferenced " + countOf(removed, "resource", "resources") + "?"
		q.Message += gcWords(items) + ". No sandbox of the registry refers to " + countOf(removed, "it", "them") + "."
	default:
		q.Title = "Compact the disk of " + sandboxWords(len(disks)) + "?"
		q.Accept = "Compact"
	}
	if volumes > 0 {
		q.Message += " A volume holds the workspace or the home of a sandbox that no longer exists; removed, its content cannot be brought back."
	}
	if len(disks) > 0 {
		q.Message += " The disk of " + countOf(len(disks), "the stopped VM sandbox ", "the stopped VM sandboxes ") + listed(disks) +
			" is rewritten in place to give back the room it no longer uses. " + countOf(len(disks), "That sandbox exists and keeps its content; do not start it", "Those sandboxes exist and keep their content; do not start them") +
			" from a terminal until this is done."
	}
	return q, disks
}

// collectTimeout bounds a removal: an image can take a minute to go and
// the disk of a VM sandbox much longer to be rewritten.
const collectTimeout = client.LifecycleTimeout

// Collect removes the resources no live sandbox refers to, after a
// confirmation in a native dialog that names them by kind: a volume among
// them is the workspace or the home of a sandbox that is gone, and does
// not come back.
//
// One kind of item removes nothing and belongs to a sandbox that exists:
// the disk of a stopped VM sandbox, which the daemon rewrites in place.
// The question names those sandboxes apart, and they are held as busy for
// as long as the removal runs, so that none is started under the rewrite
// from this application (rewrite).
//
// The daemon removes what its own list holds when it is asked, not a list
// it is handed. So the list is read again after the answer, and when it
// holds something the question did not name, nothing is removed. What
// becomes removable in the moment between that read and the removal goes
// with the rest; the result says which item the question did not name.
// One removal runs at a time, with the time the daemon needs for it.
func (h *Host) Collect() (UnreferencedView, error) {
	if !h.collecting.TryLock() {
		return UnreferencedView{}, fail(ops.New(ops.CategoryConflict, "a removal is still running").WithRemediation("wait for it to end, then read the list again"))
	}
	defer h.collecting.Unlock()
	var asked map[string]bool
	var disks []string
	var out UnreferencedView
	ok, err := confirmedWithin(h.core, h.confirm, collectTimeout+callTimeout, func(ctx context.Context, s *client.Session, where string) (Confirmation, error) {
		r, err := client.CollectGarbage(ctx, s, false)
		if err != nil {
			return Confirmation{}, err
		}
		if len(r.Items) == 0 {
			return Confirmation{}, ops.New(ops.CategoryPrecondition, "there is nothing to remove")
		}
		rows, err := client.ListSandboxes(ctx, s)
		if err != nil {
			return Confirmation{}, err
		}
		names := map[string]string{}
		for _, row := range rows {
			names[row.ID] = row.Name
		}
		asked = map[string]bool{}
		for _, it := range r.Items {
			asked[gcKey(it)] = true
		}
		var q Confirmation
		q, disks = collectQuestion(where, r.Items, names)
		return q, nil
	}, func(ctx context.Context, s *client.Session) error {
		now, err := client.CollectGarbage(ctx, s.Scoped("again"), false)
		if err != nil {
			return err
		}
		for _, it := range now.Items {
			if !asked[gcKey(it)] {
				return ops.New(ops.CategoryConflict, "there is more to remove than the question named ("+it.Kind+" "+it.Name+"); nothing was removed").
					WithRemediation("look at the list again and repeat the removal")
			}
		}
		r, err := h.rewrite(disks, func() (*client.GCReport, error) {
			return client.CollectGarbage(ctx, s.Scoped("apply"), true)
		})
		if err != nil {
			return err
		}
		out = unreferencedView(r)
		for _, it := range r.Items {
			if !asked[gcKey(it)] {
				out.Warnings = append(out.Warnings, it.Kind+" "+it.Name+" was removed although the question did not name it: it became unreferenced in the moment before the removal")
			}
		}
		return nil
	})
	if err != nil {
		return UnreferencedView{}, err
	}
	if !ok {
		return UnreferencedView{Items: []UnreferencedRow{}, Kept: []UnreferencedRow{}, Warnings: []string{}, Declined: true}, nil
	}
	h.core.Wake()
	clean(&out)
	return out, nil
}

// ReconcileRow is what a reconcile found for one sandbox. Changed is true
// when the state that was recorded is not the one that was observed.
type ReconcileRow struct {
	Name           string `json:"name"`
	Previous       string `json:"previous"`
	Observed       string `json:"observed"`
	RuntimeMissing bool   `json:"runtimeMissing"`
	Agent          string `json:"agent"`
	Access         string `json:"access"`
	Changed        bool   `json:"changed"`
}

// ReconcileView is the comparison of the daemon's registry with its
// backend.
type ReconcileView struct {
	Sandboxes []ReconcileRow `json:"sandboxes"`
	// Orphans are runtimes of the backend that no sandbox owns; they are
	// listed among the unreferenced resources too.
	Orphans []string `json:"orphans"`
	// LocksExpired counts locks nobody held any more; TokensSwept the
	// egress tokens of sandboxes that do not run.
	LocksExpired int `json:"locksExpired"`
	TokensSwept  int `json:"tokensSwept"`
}

// Reconcile has the daemon compare its registry with the backend and
// record what it observes. No sandbox is started, stopped or removed, and
// no runtime: a sandbox whose runtime is gone is recorded as such, and a
// runtime nobody owns is listed and left. What the daemon does correct on
// the way is its own bookkeeping around a sandbox that does not run: the
// SSH relay of one is stopped and its access closed, egress tokens nobody
// owns are removed, and locks nobody holds expire. (Operations of a
// daemon that died are marked failed when the daemon starts, not here.)
func (h *Host) Reconcile() (ReconcileView, error) {
	out, err := withTimeout(h.core, upkeepTimeout, func(ctx context.Context, s *client.Session) (ReconcileView, error) {
		r, err := client.Reconcile(ctx, s)
		if err != nil {
			return ReconcileView{}, err
		}
		v := ReconcileView{Sandboxes: make([]ReconcileRow, 0, len(r.Sandboxes)), Orphans: make([]string, 0, len(r.Orphans)),
			LocksExpired: r.LocksExpired, TokensSwept: r.EgressTokensSwept}
		for _, sb := range r.Sandboxes {
			v.Sandboxes = append(v.Sandboxes, ReconcileRow{Name: sb.Name, Previous: sb.Previous, Observed: sb.Observed, RuntimeMissing: sb.RuntimeMissing,
				Agent: sb.AgentObserved, Access: sb.AccessObserved, Changed: sb.Previous != sb.Observed || sb.RuntimeMissing})
		}
		sort.Slice(v.Sandboxes, func(i, j int) bool { return v.Sandboxes[i].Name < v.Sandboxes[j].Name })
		for _, o := range r.Orphans {
			v.Orphans = append(v.Orphans, o.ID)
		}
		return v, nil
	})
	if err == nil {
		h.core.Wake()
	}
	return out, err
}

// ActionImageRefresh is the kind the progress of an image refresh carries.
const ActionImageRefresh = "image-refresh"

// RefreshComponentRow is one component of the sandbox image in a refresh:
// the version the image has, the one the refresh takes, and what the
// refresh says about it.
type RefreshComponentRow struct {
	Name    string `json:"name"`
	Current string `json:"current"`
	Target  string `json:"target"`
	// Changes is true when the refresh moves the component.
	Changes bool   `json:"changes"`
	State   string `json:"state"`
	Detail  string `json:"detail" redact:"secrets"`
}

// RefreshCheckView is what a refresh of the sandbox image would change.
type RefreshCheckView struct {
	Ref        string                `json:"ref"`
	Components []RefreshComponentRow `json:"components"`
	// Changes is how many components a refresh would move.
	Changes int `json:"changes"`
}

func refreshRows(components []controlapi.ImageRefreshComponent) ([]RefreshComponentRow, int) {
	rows := make([]RefreshComponentRow, 0, len(components))
	changes := 0
	for _, c := range components {
		row := RefreshComponentRow{Name: c.Component, Current: c.Current, Target: c.Target, Changes: c.Target != c.Current, State: c.State, Detail: c.Detail}
		if row.Changes {
			changes++
		}
		rows = append(rows, row)
	}
	return rows, changes
}

// refreshes holds the one refresh or check that runs.
type refreshes struct {
	mu      sync.Mutex
	running bool
}

func (h *Host) claimRefresh() error {
	h.refresh.mu.Lock()
	defer h.refresh.mu.Unlock()
	if h.refresh.running {
		return ops.New(ops.CategoryConflict, "a refresh of the image is still running").WithRemediation("wait for it to end")
	}
	h.refresh.running = true
	return nil
}

func (h *Host) releaseRefresh() {
	h.refresh.mu.Lock()
	h.refresh.running = false
	h.refresh.mu.Unlock()
}

// refreshCheckTimeout bounds the check of a refresh: the daemon asks the
// official sources and verifies what is newer, and builds nothing.
const refreshCheckTimeout = 10 * time.Minute

// RefreshCheck asks the daemon what a refresh of the sandbox image would
// change: it asks the official sources of the agents for the newest
// release the image lock allows and verifies it. Nothing is built.
func (h *Host) RefreshCheck() (RefreshCheckView, error) {
	if err := h.claimRefresh(); err != nil {
		return RefreshCheckView{}, fail(err)
	}
	defer h.releaseRefresh()
	return withTimeout(h.core, refreshCheckTimeout, func(ctx context.Context, s *client.Session) (RefreshCheckView, error) {
		r, err := client.RefreshImage(ctx, s, true, nil)
		if err != nil {
			return RefreshCheckView{}, err
		}
		rows, changes := refreshRows(r.Components)
		return RefreshCheckView{Ref: r.Ref, Components: rows, Changes: changes}, nil
	})
}

// Refresh has the daemon refresh the agents in the sandbox image and
// returns when it ended; its steps arrive as Progress events with id
// meanwhile. One runs at a time.
//
// It is confirmed in a native dialog. A refresh from here runs whether or
// not the daemon's own daily refresh is on, so it is no stand-in for a
// run the operator may have turned off to hold the agents' versions. It
// builds an image and moves the configured reference to it: new sandboxes
// start from it, existing container sandboxes keep theirs until they are
// upgraded, and with the VM backend the tools of every VM sandbox move at
// its next start. Images of earlier refreshes that nothing uses are
// removed afterwards. What it may take is still set by the image lock.
func (h *Host) Refresh(id string) (ActionResult, error) {
	if err := h.claimRefresh(); err != nil {
		return ActionResult{}, fail(err)
	}
	defer h.releaseRefresh()
	declined := ActionResult{Kind: ActionImageRefresh, Cancelled: true, Notes: []string{}}
	octx, ocancel := context.WithTimeout(context.Background(), callTimeout)
	remote, qs, err := h.core.openNamed(octx)
	if err != nil {
		ocancel()
		return ActionResult{}, fail(err)
	}
	st, err := client.ImageStatus(octx, qs, 0)
	var host string
	if err == nil {
		// The daemon the question is about is this one, by its identity: a
		// registered name can be pointed at another workstation meanwhile.
		desc, derr := client.DescribeAccess(octx, qs)
		host, err = desc.HostUUID, derr
	}
	qs.Close()
	ocancel()
	if err != nil {
		return ActionResult{}, fail(err)
	}
	daily := "It is what the daemon's daily refresh does"
	if !st.Enabled {
		daily = "The daemon's daily refresh is turned off on " + whereOf(remote) + "; this runs one all the same"
	}
	ok, err := ask(h.confirm, Confirmation{
		Title: "Refresh the sandbox image now?",
		Message: "On " + whereOf(remote) + ": the daemon asks the official sources of the agents for the newest release the image lock allows, builds a new image and moves " + st.Ref +
			" to it. New sandboxes start from it; a container sandbox that exists keeps its image until it is upgraded, and with the VM backend the tools of every VM sandbox move at its next start. " +
			"Images of earlier refreshes that nothing uses are removed afterwards. " + daily + ".",
		Accept: "Refresh the image",
	})
	if err != nil {
		return ActionResult{}, fail(err)
	}
	if !ok {
		return declined, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), client.ImageRefreshTimeout+callTimeout)
	defer cancel()
	now, s, err := h.core.openNamed(ctx)
	if err != nil {
		return ActionResult{}, fail(err)
	}
	defer s.Close()
	moved := now != remote
	if !moved {
		desc, err := client.DescribeAccess(ctx, s)
		if err != nil {
			return ActionResult{}, fail(err)
		}
		moved = desc.HostUUID != host
	}
	if moved {
		return ActionResult{}, fail(ops.New(ops.CategoryConflict, "the daemon this application talks to changed while the question was open; nothing was refreshed").
			WithRemediation("look at the host again and repeat the refresh"))
	}
	rep := &eventReporter{emit: h.core.opts.Emit, req: ActionRequest{ID: id, Kind: ActionImageRefresh}}
	t := rep.Begin("refreshing the sandbox image")
	r, err := client.RefreshImage(ctx, s, false, client.ProgressTo(t))
	if err != nil {
		t.End(client.StatusFailed, "")
		return ActionResult{}, fail(err)
	}
	res := ActionResult{Kind: ActionImageRefresh, Notes: []string{}}
	rows, _ := refreshRows(r.Components)
	for _, c := range rows {
		line := c.Name + ": " + c.State
		if c.Changes {
			line = c.Name + ": " + c.Current + " -> " + c.Target + " (" + c.State + ")"
		}
		if c.Detail != "" {
			line += "; " + c.Detail
		}
		res.Notes = append(res.Notes, line)
	}
	res.Message = "the sandbox image is up to date: nothing newer is allowed"
	if r.Built {
		res.Message = "refreshed " + r.Ref + "; new sandboxes get it, existing ones with an upgrade"
	}
	if tools := r.Tools; tools != nil && tools.Error != "" {
		res.Notes = append(res.Notes, "the tools of the VM backend were not refreshed: "+tools.Error)
		res.Incomplete = true
	}
	t.End(client.StatusOK, res.Message)
	h.core.Wake()
	clean(&res)
	return res, nil
}
