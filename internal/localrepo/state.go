package localrepo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/darkodemic/smith/internal/atomicfile"
	"github.com/darkodemic/smith/internal/filelock"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// The client-side record of sandboxes whose repositories came from a local
// folder (ADR-0019 D4). It lives with the operator because the local
// checkouts do: `smith fetch` needs to know which folder a sandbox
// repository belongs to, and `smith destroy --purge` whether the sandbox
// still holds commits that never came back.

// StateSchemaVersion is the version of the record file.
const StateSchemaVersion = 1

// Repo ties a sandbox repository to the local checkout it came from.
type Repo struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

// Folder ties a sandbox folder to the local folder without git it came
// from (ADR-0019 section 9, B-b).
type Folder struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
	// Base maps every file the operator has seen of the sandbox folder to
	// its ID: what was transferred, then what the last fetch brought back.
	Base map[string]string `json:"base"`
	// FetchedTo is the directory the last fetch wrote; the next fetch
	// replaces it and nothing else.
	FetchedTo string `json:"fetched_to,omitempty"`
}

// Record is one sandbox created from a local folder.
type Record struct {
	SandboxID string    `json:"sandbox_id"`
	Sandbox   string    `json:"sandbox"`
	Remote    string    `json:"remote,omitempty"`
	Repos     []Repo    `json:"repos"`
	Folders   []Folder  `json:"folders,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// CheckedAt is when the sandbox repositories were last compared with
	// the local checkouts while the runtime ran; nil means never.
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// Unfetched lists "repo: branch" entries whose tip the local checkout
	// did not have at CheckedAt, and "folder: 3 changed, 1 new" entries for
	// folders whose files differ from what the operator has seen.
	Unfetched []string `json:"unfetched,omitempty"`
	// Uncommitted lists the sandbox repositories that had uncommitted
	// changes at CheckedAt; a fetch cannot bring those back.
	Uncommitted []string `json:"uncommitted,omitempty"`
}

// State is the whole record file, keyed by sandbox id (a name is reused
// after a purge, an id never is).
type State struct {
	SchemaVersion int                `json:"schema_version"`
	Sandboxes     map[string]*Record `json:"sandboxes"`
}

// DefaultStatePath is ~/.local/state/smith/local-repos.json, with
// XDG_STATE_HOME respected and SMITH_LOCAL_REPOS as an override.
func DefaultStatePath() string {
	if p := os.Getenv("SMITH_LOCAL_REPOS"); p != "" {
		return p
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, paths.DirName, "local-repos.json")
}

// LoadState reads the record file; a missing file is an empty state.
func LoadState(p string) (*State, error) {
	st := &State{SchemaVersion: StateSchemaVersion, Sandboxes: map[string]*Record{}}
	if p == "" {
		return st, nil
	}
	data, err := os.ReadFile(filepath.Clean(p))
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryPrecondition, err, "cannot read "+p)
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, p+" is not a valid local repository record").
			WithRemediation("move the file away; it only records which local folder each sandbox came from")
	}
	if st.SchemaVersion != StateSchemaVersion {
		return nil, ops.Newf(ops.CategoryUnsupported, "%s has schema_version %d, expected %d", p, st.SchemaVersion, StateSchemaVersion)
	}
	if st.Sandboxes == nil {
		st.Sandboxes = map[string]*Record{}
	}
	return st, nil
}

// Update applies fn to the record file under its lock: load, change, save
// as one step, so two smith processes finishing at the same moment (an `up`
// and a `stop`, two `up`s) never lose each other's record. A lost record
// would let `destroy --purge` delete work that was never fetched.
func Update(p string, fn func(st *State) error) error {
	if p == "" {
		return ops.New(ops.CategoryPrecondition, "no location for the local repository record (no home directory)")
	}
	unlock, err := filelock.Lock(p)
	if err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot lock the local repository record")
	}
	defer unlock()
	st, err := LoadState(p)
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return st.Save(p)
}

// Save writes the record file atomically, private to the operator.
func (s *State) Save(p string) error {
	if p == "" {
		return ops.New(ops.CategoryPrecondition, "no location for the local repository record (no home directory)")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(p))
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "cannot encode the local repository record")
	}
	return atomicfile.Write(p, append(data, '\n'), 0o600)
}

// Verified reports whether the record's last check happened during the
// sandbox's latest run, which started at runStarted (zero when it never
// ran). Commits made after a later start are not covered by an older check.
func (r *Record) Verified(runStarted time.Time) bool {
	if r.CheckedAt == nil {
		return false
	}
	return runStarted.IsZero() || !r.CheckedAt.Before(runStarted)
}
