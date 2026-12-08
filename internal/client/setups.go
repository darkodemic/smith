package client

import (
	"context"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
)

// AgentSetup is a published agent setup (agentsetup.View, ADR-0025): the
// files an agent starts with, in revisions.
type AgentSetup struct {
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

// SetupSecret is one secret a setup names (agentsetup.SecretState):
// whether it has a value, never the value.
type SetupSecret struct {
	Name       string `json:"name"`
	Set        bool   `json:"set"`
	Generation int    `json:"generation,omitempty"`
}

// ListSetups returns the published agent setups.
func ListSetups(ctx context.Context, s *Session) ([]AgentSetup, error) {
	var out []AgentSetup
	if err := ListSetupsInto(ctx, s, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListSetupsInto decodes the agent setups into out, a pointer to a slice
// of the caller's type.
func ListSetupsInto(ctx context.Context, s *Session, out any) error {
	return s.Call(ctx, controlapi.MethodSetupList, nil, out, nil, readTimeout)
}

// SetDefaultSetup makes a setup the one new sandboxes get when nothing
// else names one; an empty name clears the default.
func SetDefaultSetup(ctx context.Context, s *Session, name string) error {
	return s.Call(ctx, controlapi.MethodSetupDefaultSet, controlapi.SetupDefaultParams{Name: name}, nil, nil, readTimeout)
}

// BindSetup gives a sandbox a setup, NAME or NAME@REV; an empty setup
// gives it none. It applies at the sandbox's next start.
func BindSetup(ctx context.Context, s *Session, sandbox, setup string) error {
	return s.Call(ctx, controlapi.MethodSetupBind, controlapi.SetupBindParams{Sandbox: sandbox, Setup: setup}, nil, nil, readTimeout)
}

// ListSetupSecrets returns the secrets a setup names and whether each has
// a value.
func ListSetupSecrets(ctx context.Context, s *Session, setup string) ([]SetupSecret, error) {
	var out []SetupSecret
	err := s.Call(ctx, controlapi.MethodSetupSecretList, controlapi.SetupSecretParams{Setup: setup}, &out, nil, readTimeout)
	return out, err
}

// SetSetupSecret stores the value of a setup's secret. The value is sent
// to the daemon and not kept; nothing returns it.
func SetSetupSecret(ctx context.Context, s *Session, setup, name, value string) error {
	return s.Call(ctx, controlapi.MethodSetupSecretSet, controlapi.SetupSecretParams{Setup: setup, Name: name, Value: value}, nil, nil, readTimeout)
}

// RemoveSetupSecret deletes the value of a setup's secret.
func RemoveSetupSecret(ctx context.Context, s *Session, setup, name string) error {
	return s.Call(ctx, controlapi.MethodSetupSecretRemove, controlapi.SetupSecretParams{Setup: setup, Name: name}, nil, nil, readTimeout)
}

// SetupRevision is one published revision of a setup
// (store.AgentSetupRevision).
type SetupRevision struct {
	ID        string    `json:"id"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// SetupClaude says what a setup gives Claude Code (agentsetup.ClaudeSummary).
type SetupClaude struct {
	Instructions bool     `json:"instructions"`
	Skills       []string `json:"skills,omitempty"`
	Agents       []string `json:"agents,omitempty"`
	SettingsKeys []string `json:"settings_keys,omitempty"`
	Plugins      []string `json:"plugins,omitempty"`
}

// SetupFile is one file of a revision (agentsetup.FileEntry).
type SetupFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// SetupDetail is a setup with what its current revision holds and its
// history (agentsetup.Detail).
type SetupDetail struct {
	AgentSetup
	// Home lists the entries of the home directory the setup brings.
	Home              []string     `json:"home,omitempty"`
	MCPServers        []string     `json:"mcp_servers,omitempty"`
	Claude            *SetupClaude `json:"claude,omitempty"`
	CodexInstructions bool         `json:"codex_instructions,omitempty"`
	// Secrets are the names of the variables its MCP configuration refers
	// to; Requires what a sandbox must have for the setup to work.
	Secrets  []string `json:"secrets,omitempty"`
	Requires []string `json:"requires,omitempty"`
	// SandboxNames are the sandboxes that use the setup.
	SandboxNames []string         `json:"sandboxes,omitempty"`
	History      []*SetupRevision `json:"history"`
	FileList     []SetupFile      `json:"file_list,omitempty"`
}

// ShowSetup returns one setup; with files also the file list of its
// current revision.
func ShowSetup(ctx context.Context, s *Session, name string, files bool) (*SetupDetail, error) {
	var out SetupDetail
	if err := s.Call(ctx, controlapi.MethodSetupShow, controlapi.SetupShowParams{Name: name, Files: files}, &out, nil, readTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetupRemoval says what the removal of a setup did
// (agentsetup.RemoveResult).
type SetupRemoval struct {
	Setup        string `json:"setup"`
	Revisions    int    `json:"revisions"`
	BlobsRemoved int    `json:"blobs_removed"`
	// Unbound names the sandboxes that lost the setup.
	Unbound []string `json:"unbound,omitempty"`
	// Unread names the revisions whose manifest could not be read; the
	// values of variables only they declared may stay in the secret store.
	Unread []string `json:"unread_revisions,omitempty"`
}

// RemoveSetup removes a setup and its revisions from the workstation. The
// daemon refuses while sandboxes use it unless force is set, which unbinds
// them.
func RemoveSetup(ctx context.Context, s *Session, name string, force bool) (*SetupRemoval, error) {
	var out SetupRemoval
	if err := s.Call(ctx, controlapi.MethodSetupRemove, controlapi.SetupRemoveParams{Name: name, Force: force}, &out, nil, readTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

// States of an OAuth grant (store.GrantActive, store.GrantExpired).
const (
	GrantActive  = "active"
	GrantExpired = "expired"
)

// SetupGrant is the OAuth grant of one MCP server of a setup
// (store.AgentSetupGrant): where its tokens are used and whether they
// still work. The tokens are in smithd's secret store and not in it.
type SetupGrant struct {
	Setup     string    `json:"setup"`
	Server    string    `json:"server"`
	URL       string    `json:"url"`
	Issuer    string    `json:"issuer"`
	Scope     string    `json:"scope,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Status    string    `json:"status"`
	LastError string    `json:"last_error,omitempty"`
}

// ListSetupGrants returns the OAuth grants of a setup, or of every setup
// when the name is empty.
func ListSetupGrants(ctx context.Context, s *Session, setup string) ([]SetupGrant, error) {
	var out []SetupGrant
	err := s.Call(ctx, controlapi.MethodSetupOAuthList, controlapi.SetupOAuthParams{Setup: setup}, &out, nil, readTimeout)
	return out, err
}

// RemoveSetupGrant deletes the OAuth grant of an MCP server with its
// tokens; agents lose access to the server at once.
func RemoveSetupGrant(ctx context.Context, s *Session, setup, server string) error {
	return s.Call(ctx, controlapi.MethodSetupOAuthRemove, controlapi.SetupOAuthParams{Setup: setup, Server: server}, nil, nil, readTimeout)
}
