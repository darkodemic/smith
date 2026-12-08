package agentsetup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

// Service is the daemon side of agent setups: it receives revisions from
// clients, keeps their content in a content-addressed blob store under the
// state directory and records which revision each setup is at. It never
// reads the operator's home.
type Service struct {
	store *store.Store
	dir   string
	now   func() time.Time
	mu    sync.Mutex
	// names turns a sandbox ID into its name for messages and views; the
	// daemon wires it, tests may leave it nil.
	names func(ctx context.Context, id string) string
	// secrets holds the values of setup secrets; nil without a store.
	secrets secrets.Store
	// hook brings running sandboxes of a setup to a new revision; the
	// sandbox service sets it and it returns the sandboxes it refreshed.
	hook PublishHook
	// grantMu orders grant writes against refreshes; gwKey caches the
	// gateway key.
	grantMu sync.Mutex
	gwKey   []byte
}

// NewService wires the service; dir is <state>/setups.
func NewService(st *store.Store, dir string) *Service {
	return &Service{store: st, dir: dir, now: time.Now}
}

// Dir is the service's state directory.
func (s *Service) Dir() string { return s.dir }

// BlobDir holds content addressed by hash.
func (s *Service) BlobDir() string { return filepath.Join(s.dir, "blobs") }

// PublishRequest proposes a revision of a setup.
type PublishRequest struct {
	Owner    string
	Origin   string
	Mode     string
	Revision Revision
}

// BeginResult tells the client what to upload.
type BeginResult struct {
	RevisionID string   `json:"revision_id"`
	Missing    []string `json:"missing"`
	// Current is true when the setup is already at this revision.
	Current bool `json:"current"`
	// New is true when the setup does not exist yet on this host.
	New bool `json:"new"`
}

// CommitResult is the outcome of a publish.
type CommitResult struct {
	Setup      string `json:"setup"`
	RevisionID string `json:"revision_id"`
	Previous   string `json:"previous,omitempty"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	Changed    bool   `json:"changed"`
	Created    bool   `json:"created"`
	// Refreshed names running sandboxes that got the revision at once.
	Refreshed []string `json:"refreshed,omitempty"`
	// NeedsRestart names what changed that a running agent reads only when
	// it starts.
	NeedsRestart []string `json:"needs_restart,omitempty"`
	// Unread names the revisions, of any setup, whose manifest could not
	// be read. While one exists no unused content is removed, because what
	// it uses is unknown.
	Unread []UnreadRevision `json:"unread_revisions,omitempty"`
}

// UnreadRevision is a stored revision whose manifest no longer decodes.
type UnreadRevision struct {
	Setup    string `json:"setup"`
	Revision string `json:"revision"`
}

// BlobPiece is a sequential piece of one blob.
type BlobPiece struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Data   []byte `json:"data"`
}

// BlobProgress reports how much of a blob the daemon holds.
type BlobProgress struct {
	SHA256   string `json:"sha256"`
	Received int64  `json:"received"`
	Complete bool   `json:"complete"`
}

// check validates a publish request and the caller's right to it.
func (s *Service) check(ctx context.Context, req *PublishRequest) (*store.AgentSetup, string, error) {
	if req.Owner == "" {
		return nil, "", ops.New(ops.CategoryUnauthorized, "the caller has no owner identity for setups")
	}
	if req.Mode != ModeSync && req.Mode != ModeSnapshot {
		return nil, "", ops.Newf(ops.CategoryInvalidInput, "mode must be %s or %s", ModeSync, ModeSnapshot)
	}
	if err := req.Revision.Validate(); err != nil {
		return nil, "", err
	}
	id, err := req.Revision.ID()
	if err != nil {
		return nil, "", err
	}
	existing, err := s.store.GetAgentSetup(ctx, req.Revision.Setup)
	if err != nil && ops.CategoryOf(err) != ops.CategoryNotFound {
		return nil, "", err
	}
	if existing != nil && existing.Owner != req.Owner {
		return nil, "", ops.Newf(ops.CategoryUnauthorized, "setup %s belongs to another account (%s)", existing.Name, existing.Owner)
	}
	return existing, id, nil
}

// Begin validates a proposed revision and lists the content the daemon does
// not have yet.
func (s *Service) Begin(ctx context.Context, req PublishRequest) (*BeginResult, error) {
	existing, id, err := s.check(ctx, &req)
	if err != nil {
		return nil, err
	}
	res := &BeginResult{RevisionID: id, Missing: []string{}, New: existing == nil}
	res.Current = existing != nil && existing.CurrentRevision == id && existing.Mode == req.Mode
	seen := map[string]bool{}
	for _, f := range req.Revision.Files {
		if seen[f.SHA256] {
			continue
		}
		seen[f.SHA256] = true
		if !s.haveBlob(f.SHA256, f.Size) {
			res.Missing = append(res.Missing, f.SHA256)
		}
	}
	sort.Strings(res.Missing)
	return res, nil
}

// haveBlob reports whether a complete blob of the given size is stored.
func (s *Service) haveBlob(sum string, size int64) bool {
	info, err := os.Lstat(filepath.Join(s.BlobDir(), sum))
	return err == nil && info.Mode().IsRegular() && info.Size() == size
}

// PutBlobs stores pieces of blobs. A piece must continue its blob exactly
// where the daemon's copy ends (offset 0 starts over); the last piece is
// checked against the hash before the blob becomes visible.
func (s *Service) PutBlobs(pieces []BlobPiece) ([]BlobProgress, error) {
	var total int
	for _, p := range pieces {
		total += len(p.Data)
	}
	if total > BlobBatchBytes {
		return nil, ops.Newf(ops.CategoryInvalidInput, "a blob request carries at most %d bytes", BlobBatchBytes)
	}
	if err := os.MkdirAll(s.BlobDir(), 0o700); err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot create the setup blob store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]BlobProgress, 0, len(pieces))
	for _, p := range pieces {
		prog, err := s.putPiece(p)
		if err != nil {
			return nil, err
		}
		out = append(out, prog)
	}
	return out, nil
}

func (s *Service) putPiece(p BlobPiece) (BlobProgress, error) {
	if !ValidHash(p.SHA256) {
		return BlobProgress{}, ops.New(ops.CategoryInvalidInput, "blob hash is not a SHA-256")
	}
	if p.Size < 0 || p.Size > MaxFileBytes || p.Offset < 0 || p.Offset+int64(len(p.Data)) > p.Size {
		return BlobProgress{}, ops.Newf(ops.CategoryInvalidInput, "blob %s: piece %d+%d does not fit a size of %d", p.SHA256, p.Offset, len(p.Data), p.Size)
	}
	if s.haveBlob(p.SHA256, p.Size) {
		return BlobProgress{SHA256: p.SHA256, Received: p.Size, Complete: true}, nil
	}
	part := filepath.Join(s.BlobDir(), ".part-"+p.SHA256)
	flags := os.O_WRONLY | os.O_CREATE | os.O_APPEND
	if p.Offset == 0 {
		flags |= os.O_TRUNC
	}
	if info, err := os.Lstat(part); err == nil {
		if !info.Mode().IsRegular() {
			return BlobProgress{}, ops.New(ops.CategoryBackend, "blob store entry "+part+" is not a regular file")
		}
		if p.Offset != 0 && info.Size() != p.Offset {
			return BlobProgress{}, ops.Newf(ops.CategoryConflict, "blob %s: the daemon holds %d bytes, the piece starts at %d", p.SHA256, info.Size(), p.Offset).
				WithRemediation("push again")
		}
	} else if p.Offset != 0 {
		return BlobProgress{}, ops.Newf(ops.CategoryConflict, "blob %s: the piece starts at %d but nothing was received", p.SHA256, p.Offset).
			WithRemediation("push again")
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return BlobProgress{}, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	if _, err := f.Write(p.Data); err != nil {
		_ = f.Close()
		return BlobProgress{}, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	if err := f.Close(); err != nil {
		return BlobProgress{}, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	received := p.Offset + int64(len(p.Data))
	if received < p.Size {
		return BlobProgress{SHA256: p.SHA256, Received: received}, nil
	}
	sum, err := hashPath(part)
	if err != nil {
		return BlobProgress{}, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	if sum != p.SHA256 {
		_ = os.Remove(part)
		return BlobProgress{}, ops.Newf(ops.CategoryInvalidInput, "blob %s arrived with the hash %s", p.SHA256, sum).WithRemediation("push again")
	}
	if err := os.Rename(part, filepath.Join(s.BlobDir(), p.SHA256)); err != nil {
		return BlobProgress{}, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	return BlobProgress{SHA256: p.SHA256, Received: received, Complete: true}, nil
}

func hashPath(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", err
	}
	return HashBytes(data), nil
}

// Commit records the revision once every blob is stored and makes it the
// setup's current revision.
func (s *Service) Commit(ctx context.Context, req PublishRequest) (*CommitResult, error) {
	res, prev, err := s.commitLocked(ctx, req)
	if err != nil || !res.Changed || s.hook == nil {
		return res, err
	}
	// Running sandboxes of the setup follow outside the lock: the hook
	// reaches into the sandbox service, which may call back into this one.
	res.Refreshed = s.hook(ctx, req.Revision.Setup, &req.Revision)
	res.NeedsRestart = RestartNeeded(prev, &req.Revision)
	return res, nil
}

// commitLocked records the revision under the lock and returns the
// previous current revision for the restart check.
func (s *Service) commitLocked(ctx context.Context, req PublishRequest) (*CommitResult, *Revision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, id, err := s.check(ctx, &req)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range req.Revision.Files {
		if !s.haveBlob(f.SHA256, f.Size) {
			return nil, nil, ops.Newf(ops.CategoryPrecondition, "%s has not been uploaded", f.Path).WithRemediation("push again")
		}
	}
	canon, err := req.Revision.Canonical()
	if err != nil {
		return nil, nil, ops.Wrap(ops.CategoryInternal, err, "revision is not serializable")
	}
	now := s.now().UTC()
	if err := s.store.PutAgentSetup(ctx, &store.AgentSetup{Name: req.Revision.Setup, Owner: req.Owner, Origin: req.Origin, Mode: req.Mode,
		CurrentRevision: currentOf(existing), CreatedAt: createdOf(existing, now), UpdatedAt: now}); err != nil {
		return nil, nil, err
	}
	if err := s.store.PutAgentSetupRevision(ctx, &store.AgentSetupRevision{ID: id, Setup: req.Revision.Setup, Manifest: string(canon),
		Files: len(req.Revision.Files), Bytes: req.Revision.TotalBytes(), CreatedAt: now}); err != nil {
		return nil, nil, err
	}
	if err := s.store.PutAgentSetup(ctx, &store.AgentSetup{Name: req.Revision.Setup, Owner: req.Owner, Origin: req.Origin, Mode: req.Mode,
		CurrentRevision: id, CreatedAt: createdOf(existing, now), UpdatedAt: now}); err != nil {
		return nil, nil, err
	}
	res := &CommitResult{Setup: req.Revision.Setup, RevisionID: id, Files: len(req.Revision.Files), Bytes: req.Revision.TotalBytes(),
		Created: existing == nil, Previous: currentOf(existing)}
	res.Changed = res.Previous != id
	var prev *Revision
	if res.Changed && res.Previous != "" {
		prev, _ = s.Revision(ctx, res.Previous)
	}
	// The live tree follows at once, so running sandboxes of the setup see
	// the revision; a failure here is healed by the next commit or by the
	// daemon's start, and the revision itself is already recorded.
	if err := s.materialize(&req.Revision, s.LiveDir(req.Revision.Setup)); err != nil {
		return res, nil, ops.Wrap(ops.CategoryBackend, err, "revision recorded, but the live tree could not be updated")
	}
	if res.Changed {
		if _, err := s.pruneRevisions(ctx, req.Revision.Setup); err != nil {
			return res, nil, err
		}
		_, unread, err := s.sweepBlobs(ctx)
		if err != nil {
			return res, nil, err
		}
		res.Unread = unread
	}
	return res, prev, nil
}

func currentOf(a *store.AgentSetup) string {
	if a == nil {
		return ""
	}
	return a.CurrentRevision
}

func createdOf(a *store.AgentSetup, now time.Time) time.Time {
	if a == nil {
		return now
	}
	return a.CreatedAt
}

// View is one setup as list and show print it.
type View struct {
	Name      string    `json:"name"`
	Mode      string    `json:"mode"`
	Owner     string    `json:"owner"`
	Origin    string    `json:"origin"`
	Revision  string    `json:"revision,omitempty"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	Revisions int       `json:"revisions"`
	Sandboxes int       `json:"sandboxes"`
	Default   bool      `json:"default"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ClaudeSummary names what the claude part of a revision holds.
type ClaudeSummary struct {
	Instructions bool     `json:"instructions"`
	Skills       []string `json:"skills,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	SettingsKeys []string `json:"settings_keys,omitempty"`
	Plugins      []string `json:"plugins,omitempty"`
}

// Detail is a setup with its current revision and history.
type Detail struct {
	View
	Home              []string                    `json:"home,omitempty"`
	MCPServers        []string                    `json:"mcp_servers,omitempty"`
	Claude            *ClaudeSummary              `json:"claude,omitempty"`
	CodexInstructions bool                        `json:"codex_instructions,omitempty"`
	Secrets           []string                    `json:"secrets,omitempty"`
	Requires          []string                    `json:"requires,omitempty"`
	Sandboxes         []string                    `json:"sandboxes,omitempty"`
	History           []*store.AgentSetupRevision `json:"history"`
	FileList          []FileEntry                 `json:"file_list,omitempty"`
}

// List returns every setup.
func (s *Service) List(ctx context.Context) ([]View, error) {
	setups, err := s.store.ListAgentSetups(ctx)
	if err != nil {
		return nil, err
	}
	def, err := s.store.AgentSetupDefault(ctx, store.GlobalSetupScope)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(setups))
	for _, a := range setups {
		v, err := s.view(ctx, a, def)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

func (s *Service) view(ctx context.Context, a *store.AgentSetup, def string) (*View, error) {
	v := &View{Name: a.Name, Mode: a.Mode, Owner: a.Owner, Origin: a.Origin, Revision: a.CurrentRevision, Default: a.Name == def, UpdatedAt: a.UpdatedAt}
	history, err := s.store.ListAgentSetupRevisions(ctx, a.Name)
	if err != nil {
		return nil, err
	}
	v.Revisions = len(history)
	bindings, err := s.store.SandboxSetupsOf(ctx, a.Name)
	if err != nil {
		return nil, err
	}
	v.Sandboxes = len(bindings)
	for _, r := range history {
		if r.ID == a.CurrentRevision {
			v.Files, v.Bytes = r.Files, r.Bytes
		}
	}
	return v, nil
}

// Show returns one setup; withFiles adds the current revision's file list.
func (s *Service) Show(ctx context.Context, name string, withFiles bool) (*Detail, error) {
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return nil, err
	}
	def, err := s.store.AgentSetupDefault(ctx, store.GlobalSetupScope)
	if err != nil {
		return nil, err
	}
	v, err := s.view(ctx, a, def)
	if err != nil {
		return nil, err
	}
	d := &Detail{View: *v}
	if d.History, err = s.store.ListAgentSetupRevisions(ctx, name); err != nil {
		return nil, err
	}
	bindings, err := s.store.SandboxSetupsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, b := range bindings {
		label := s.sandboxName(ctx, b.SandboxID)
		if b.PinnedRevision != "" {
			label += "@" + b.PinnedRevision[:12]
		}
		d.Sandboxes = append(d.Sandboxes, label)
	}
	if a.CurrentRevision == "" {
		return d, nil
	}
	rev, err := s.Revision(ctx, a.CurrentRevision)
	if err != nil {
		return nil, err
	}
	d.Home, d.Secrets, d.Requires = rev.Home, rev.Secrets, rev.Requires
	d.MCPServers = rev.MCPServers
	d.CodexInstructions = rev.Codex != nil && rev.Codex.Instructions
	if c := rev.Claude; c != nil {
		sum := &ClaudeSummary{Instructions: c.Instructions, Skills: c.Skills, Agents: c.Agents, Plugins: c.Plugins}
		for k := range c.Settings {
			sum.SettingsKeys = append(sum.SettingsKeys, k)
		}
		sort.Strings(sum.SettingsKeys)
		d.Claude = sum
	}
	if withFiles {
		d.FileList = rev.Files
	}
	return d, nil
}

// Revision loads and decodes one revision.
func (s *Service) Revision(ctx context.Context, id string) (*Revision, error) {
	r, err := s.store.GetAgentSetupRevision(ctx, id)
	if err != nil {
		return nil, err
	}
	return decodeRevision(id, r.Manifest)
}

// decodeRevision decodes the stored manifest of revision id.
func decodeRevision(id, manifest string) (*Revision, error) {
	var rev Revision
	if err := json.Unmarshal([]byte(manifest), &rev); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "setup revision "+id+" is corrupt")
	}
	return &rev, nil
}

// SetDefault makes a setup the default of new sandboxes; "" clears it.
func (s *Service) SetDefault(ctx context.Context, name string) (string, error) {
	if name != "" {
		if _, err := s.store.GetAgentSetup(ctx, name); err != nil {
			return "", err
		}
	}
	if err := s.store.SetAgentSetupDefault(ctx, store.GlobalSetupScope, name, s.now().UTC()); err != nil {
		return "", err
	}
	return name, nil
}

// Default returns the default setup, "" when none.
func (s *Service) Default(ctx context.Context) (string, error) {
	return s.store.AgentSetupDefault(ctx, store.GlobalSetupScope)
}

// RemoveResult reports a removal.
type RemoveResult struct {
	Setup        string `json:"setup"`
	Revisions    int    `json:"revisions"`
	BlobsRemoved int    `json:"blobs_removed"`
	// Unbound names the sandboxes that lost the setup.
	Unbound []string `json:"unbound,omitempty"`
	// Unread names the revisions whose manifest could not be read; the
	// values of secrets only they declared may stay in the secret store.
	Unread []string `json:"unread_revisions,omitempty"`
	// UnreadElsewhere names the revisions of other setups whose manifest
	// could not be read. While one exists no unused content is removed,
	// because what it uses is unknown.
	UnreadElsewhere []UnreadRevision `json:"unread_elsewhere,omitempty"`
}

// Remove deletes a setup, its revisions, its trees and the content no other
// setup uses. Only the owner may remove it. Sandboxes bound to it stop the
// removal unless unbind is set; then they lose the setup from their next
// start.
func (s *Service) Remove(ctx context.Context, owner, name string, unbind bool) (*RemoveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return nil, err
	}
	if a.Owner != owner {
		return nil, ops.Newf(ops.CategoryUnauthorized, "setup %s belongs to another account (%s)", name, a.Owner)
	}
	bindings, err := s.store.SandboxSetupsOf(ctx, name)
	if err != nil {
		return nil, err
	}
	res := &RemoveResult{Setup: name}
	for _, b := range bindings {
		res.Unbound = append(res.Unbound, s.sandboxName(ctx, b.SandboxID))
	}
	if len(bindings) > 0 && !unbind {
		return nil, ops.Newf(ops.CategoryConflict, "setup %s is used by %s", name, strings.Join(res.Unbound, ", ")).
			WithRemediation("bind them to another setup with `smith setup bind`, or pass --force to remove it anyway; they start without a setup then")
	}
	history, err := s.store.ListAgentSetupRevisions(ctx, name)
	if err != nil {
		return nil, err
	}
	grants, err := s.store.ListAgentSetupGrants(ctx, name)
	if err != nil {
		return nil, err
	}
	// Secrets go before the bindings, so that a failure here leaves the
	// sandboxes with their setup.
	if res.Unread, err = s.dropSecrets(ctx, name, history, grants); err != nil {
		return nil, err
	}
	for _, b := range bindings {
		if err := s.store.DeleteSandboxSetup(ctx, b.SandboxID); err != nil {
			return nil, err
		}
	}
	if err := s.store.DeleteAgentSetup(ctx, name); err != nil {
		return nil, err
	}
	_ = os.RemoveAll(filepath.Join(s.dir, name))
	n, unread, err := s.sweepBlobs(ctx)
	if err != nil {
		return nil, err
	}
	res.Revisions, res.BlobsRemoved, res.UnreadElsewhere = len(history), n, unread
	return res, nil
}

// dropSecrets removes the secret values a removed setup leaves behind: the
// variables any of its revisions declared and the tokens of its grants, so
// that a later setup of the same name starts without them. A secret
// reference is a hash of setup and variable, so the store cannot be searched
// for what a setup owns; the variable names come from the manifests, and the
// revisions whose manifest cannot be read are returned for the caller to
// report.
func (s *Service) dropSecrets(ctx context.Context, name string, history []*store.AgentSetupRevision, grants []*store.AgentSetupGrant) ([]string, error) {
	if s.secrets == nil {
		return nil, nil
	}
	refs := map[string]bool{}
	var unread []string
	for _, h := range history {
		vars, ok, err := s.revisionSecrets(ctx, h.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			unread = append(unread, h.ID)
			continue
		}
		for _, v := range vars {
			refs[SecretRef(name, v)] = true
		}
	}
	for _, g := range grants {
		refs[g.SecretRef] = true
	}
	for ref := range refs {
		if err := s.secrets.Remove(ctx, ref); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return nil, ops.Wrap(ops.CategoryBackend, err, "a secret of setup "+name+" could not be removed; the setup stays")
		}
	}
	return unread, nil
}

// sweepBlobs removes blobs and leftover pieces no revision references. A
// revision whose manifest cannot be read may reference any blob, so while
// one exists no blob is removed; such revisions are returned for the caller
// to report, and the sweep after the last of them is gone removes what they
// held. Abandoned pieces go regardless: no manifest references a piece.
func (s *Service) sweepBlobs(ctx context.Context) (removed int, unread []UnreadRevision, err error) {
	keep := map[string]bool{}
	setups, err := s.store.ListAgentSetups(ctx)
	if err != nil {
		return 0, nil, err
	}
	for _, a := range setups {
		history, err := s.store.ListAgentSetupRevisions(ctx, a.Name)
		if err != nil {
			return 0, nil, err
		}
		for _, h := range history {
			r, err := s.store.GetAgentSetupRevision(ctx, h.ID)
			if err != nil {
				return 0, nil, err
			}
			rev, err := decodeRevision(h.ID, r.Manifest)
			if err != nil {
				unread = append(unread, UnreadRevision{Setup: a.Name, Revision: h.ID})
				continue
			}
			for _, f := range rev.Files {
				keep[f.SHA256] = true
			}
		}
	}
	entries, err := os.ReadDir(s.BlobDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, unread, nil
		}
		return 0, unread, ops.Wrap(ops.CategoryBackend, err, "setup blob store")
	}
	for _, e := range entries {
		name := e.Name()
		if keep[name] || (!ValidHash(name) && !strings.HasPrefix(name, ".part-")) {
			continue
		}
		if ValidHash(name) && len(unread) > 0 {
			continue
		}
		// A piece of an upload another client is still sending is left
		// alone; an abandoned one goes after an hour.
		if strings.HasPrefix(name, ".part-") {
			if info, err := e.Info(); err != nil || s.now().Sub(info.ModTime()) < time.Hour {
				continue
			}
		}
		if err := os.Remove(filepath.Join(s.BlobDir(), name)); err == nil && ValidHash(name) {
			removed++
		}
	}
	return removed, unread, nil
}

// SetSandboxNames wires the lookup of sandbox names for messages and views.
func (s *Service) SetSandboxNames(f func(ctx context.Context, id string) string) { s.names = f }

func (s *Service) sandboxName(ctx context.Context, id string) string {
	if s.names != nil {
		if n := s.names(ctx, id); n != "" {
			return n
		}
	}
	return id
}

// PublishHook brings the running sandboxes of a setup to a new revision and
// returns their names.
type PublishHook func(ctx context.Context, setup string, rev *Revision) []string

// SetPublishHook wires the refresh of running sandboxes after a publish.
func (s *Service) SetPublishHook(h PublishHook) { s.hook = h }

// RestartNeeded lists what changed between two revisions that a running
// agent reads only when it starts: Claude Code watches skills, agents and
// settings files, and the hook refreshes home links and settings keys, but
// instructions, MCP servers, plugins, the permission mode and secrets take
// effect with the next start.
func RestartNeeded(prev, cur *Revision) []string {
	if prev == nil || cur == nil {
		return nil
	}
	files := func(r *Revision, pred func(string) bool) string {
		var b strings.Builder
		for _, f := range r.Files {
			if pred(f.Path) {
				b.WriteString(f.Path + "=" + f.SHA256 + ";")
			}
		}
		return b.String()
	}
	is := func(p string) func(string) bool { return func(x string) bool { return x == p } }
	under := func(p string) func(string) bool { return func(x string) bool { return strings.HasPrefix(x, p+"/") } }
	var out []string
	if files(prev, is(ClaudeInstructions)) != files(cur, is(ClaudeInstructions)) {
		out = append(out, "instructions")
	}
	if files(prev, is(SetupMCP)) != files(cur, is(SetupMCP)) {
		out = append(out, "MCP servers")
	}
	if files(prev, is(CodexInstructions)) != files(cur, is(CodexInstructions)) {
		out = append(out, "Codex instructions")
	}
	if files(prev, under(ClaudePluginsDir)) != files(cur, under(ClaudePluginsDir)) {
		out = append(out, "plugins")
	}
	mode := func(r *Revision) string {
		if r.Claude == nil {
			return ""
		}
		return r.Claude.PermissionMode
	}
	if mode(prev) != mode(cur) {
		out = append(out, "permission mode")
	}
	if strings.Join(prev.Secrets, ",") != strings.Join(cur.Secrets, ",") {
		out = append(out, "secrets")
	}
	return out
}
