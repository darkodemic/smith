// Package controlapi defines the method names and parameter shapes shared by
// smithd and the smith client. Results reuse the sandbox service types so
// that the CLI renders exactly what the daemon recorded.
package controlapi

import (
	"encoding/json"
	"time"
)

// Method names. The namespace prefix tells the client which role may call a
// method; the daemon enforces it server-side regardless.
const (
	MethodPing             = "ping"
	MethodSystemInfo       = "system.info"
	MethodSystemReconcile  = "system.reconcile"
	MethodSandboxCreate    = "sandbox.create"
	MethodSandboxStart     = "sandbox.start"
	MethodSandboxStop      = "sandbox.stop"
	MethodSandboxResume    = "sandbox.resume"
	MethodSandboxDestroy   = "sandbox.destroy"
	MethodSandboxList      = "sandbox.list"
	MethodSandboxInspect   = "sandbox.inspect"
	MethodSandboxPurgePlan = "sandbox.purge_plan"
	MethodSandboxPause     = "sandbox.pause"
	MethodSandboxUnpause   = "sandbox.unpause"
	MethodAgentStop        = "agent.stop"
	MethodAgentResume      = "agent.resume"
	MethodAgentSwitch      = "agent.switch"
	MethodAgentRotation    = "agent.rotation"
	MethodOperationGet     = "operation.get"
	MethodSystemGC         = "system.gc"
	MethodSystemLegacy     = "system.legacy"
	MethodSystemManaged    = "system.managed-settings" // the managed settings label of the configured image, and with Deep its /etc/claude-code listing (T-0025)
	MethodSystemStats      = "system.stats"
	MethodSandboxLogs      = "sandbox.logs"
	MethodSandboxExport    = "sandbox.export"
	MethodSandboxImport    = "sandbox.import"
	MethodSandboxUpgrade   = "sandbox.upgrade"
	// Image import moves a `docker save` archive into the runtime account's
	// daemon in chunks bounded by the control line limit (ADR-0013).
	MethodImageImportBegin  = "image.import.begin"
	MethodImageImportChunk  = "image.import.chunk"
	MethodImageImportCommit = "image.import.commit"
	MethodImageImportAbort  = "image.import.abort"
	// Blob transfers carry an archive that does not fit one line of the
	// control protocol (ADR-0016 F2): an upload a later call names
	// (sandbox.import with UploadID), and a download a call leaves
	// (sandbox.export with Download).
	MethodBlobUploadBegin   = "blob.upload.begin"
	MethodBlobUploadChunk   = "blob.upload.chunk"
	MethodBlobUploadCommit  = "blob.upload.commit"
	MethodBlobUploadAbort   = "blob.upload.abort"
	MethodBlobDownloadChunk = "blob.download.chunk"
	MethodBlobDownloadEnd   = "blob.download.end"
	// Image status tells whether a reference resolves on the runtime
	// account's daemon, so that `smith install` builds and imports only a
	// missing image (ADR-0018 D9). Read-only; it never pulls.
	MethodImageStatus = "image.status"
	// Image refresh resolves newer releases of the image's fast-moving
	// components from their official sources and verifies them (ADR-0027
	// D3). With Check it builds nothing.
	MethodImageRefresh = "image.refresh"
	// Image refresh status reports the policy, the image's components, the
	// last refresh and the next daily one (ADR-0027 D4). Read-only.
	MethodImageRefreshStatus = "image.refresh.status"
	// The egress log is what the proxy recorded for one sandbox: the hosts
	// it reached and the requests that were refused. Read-only.
	MethodEgressLog = "egress.log"

	// Auth profiles and trusted projects (pre-v1 auth). Secret-carrying
	// methods are registered as sensitive: their parameters never reach the
	// journal or the logs.
	MethodAuthAdd            = "auth.add"
	MethodAuthImport         = "auth.import"
	MethodAuthList           = "auth.list"
	MethodAuthInspect        = "auth.inspect"
	MethodAuthCheck          = "auth.check"
	MethodAuthGatewayModels  = "auth.gateway.models" // the models a gateway allows a key, for the model pick of `auth add` (T-0027)
	MethodAuthRename         = "auth.rename"
	MethodAuthSet            = "auth.set"
	MethodAuthRouteAdd       = "auth.route.add" // a route for one more protocol on a gateway profile (ADR-0032 D1)
	MethodAuthRouteSet       = "auth.route.set"
	MethodAuthRouteRemove    = "auth.route.remove"
	MethodAuthEnable         = "auth.enable"
	MethodAuthDisable        = "auth.disable"
	MethodAuthRemove         = "auth.remove"
	MethodAuthDefaultSet     = "auth.default.set"
	MethodAuthDefaultClear   = "auth.default.clear"
	MethodAuthDefaultList    = "auth.default.list"
	MethodAuthUsage          = "auth.usage"         // usage windows and limited sandboxes (ADR-0026 D5, D7)
	MethodAuthUsageHistory   = "auth.usage.history" // token usage over time (ADR-0026 D6)
	MethodProjectAdd         = "project.add"
	MethodProjectList        = "project.list"
	MethodProjectShow        = "project.show"
	MethodProjectAuthAllow   = "project.auth.allow"
	MethodProjectAuthRevoke  = "project.auth.revoke"
	MethodProjectAuthApply   = "project.auth.apply"
	MethodProjectAuthExplain = "project.auth.explain"

	// Agent setups (ADR-0025).
	MethodSetupPublishBegin  = "setup.publish.begin"
	MethodSetupBlobPut       = "setup.blob.put"
	MethodSetupPublishCommit = "setup.publish.commit"
	MethodSetupList          = "setup.list"
	MethodSetupShow          = "setup.show"
	MethodSetupDefaultSet    = "setup.default.set"
	MethodSetupRemove        = "setup.remove"
	MethodSetupBind          = "setup.bind"
	MethodSetupSecretSet     = "setup.secret.set"
	MethodSetupSecretList    = "setup.secret.list"
	MethodSetupSecretRemove  = "setup.secret.remove"
	MethodSetupOAuthPut      = "setup.oauth.put"
	MethodSetupOAuthList     = "setup.oauth.list"
	MethodSetupOAuthRemove   = "setup.oauth.remove"
)

// ADR-0015 M10b: project repositories. The list itself travels with
// project.add; these two edit it afterwards.
const (
	MethodProjectRepoAdd    = "project.repo.add"
	MethodProjectRepoRemove = "project.repo.remove"
)

// ADR-0018 D2: per-project defaults for new sandboxes.
const MethodProjectSet = "project.set"

// PingResult answers ping.
type PingResult struct {
	Version   string    `json:"version"`
	Protocol  int       `json:"protocol"`
	DaemonUID int       `json:"daemon_uid"`
	Time      time.Time `json:"time"`
	// Role is the role the daemon derived for the caller, so that a remote
	// doctor can tell an operator channel from a local one.
	Role string `json:"role"`
	// Starting is true while smithd still reconciles its sandboxes after a
	// start: ping answers in that time, every other call is refused with
	// control.CodeStartingUp, so a client that waits for the daemon reads
	// this field instead of the refusal.
	Starting bool `json:"starting,omitempty"`
}

// SystemInfoResult describes the daemon and its backend.
type SystemInfoResult struct {
	Version        string `json:"version"`
	Backend        string `json:"backend"`
	ServerVersion  string `json:"server_version"`
	APIVersion     string `json:"api_version"`
	Rootless       bool   `json:"rootless"`
	DaemonUID      int    `json:"daemon_uid"`
	CgroupVersion  int    `json:"cgroup_version"`
	CgroupDriver   string `json:"cgroup_driver"`
	StorageDriver  string `json:"storage_driver"`
	SupportsPause  bool   `json:"supports_pause"`
	StateDir       string `json:"state_dir"`
	ControlSocket  string `json:"control_socket"`
	RuntimeAccount string `json:"runtime_account"`
	// Backends lists every backend the daemon probed at start, the
	// container one first (ADR-0037 D8); the fields above describe the
	// container backend alone.
	Backends []BackendInfoResult `json:"backends,omitempty"`
}

// BackendInfoResult is one probed backend of system.info.
type BackendInfoResult struct {
	Name          string `json:"name"`
	ServerVersion string `json:"server_version,omitempty"`
	StorageDriver string `json:"storage_driver,omitempty"`
	SupportsPause bool   `json:"supports_pause"`
}

// UsageHistoryParams select the period and the grouping of the usage
// history (ADR-0026 D6): By is profile, project, model or sandbox.
type UsageHistoryParams struct {
	Since time.Time `json:"since"`
	By    string    `json:"by,omitempty"`
}

// NameParams addresses a sandbox by name.
type NameParams struct {
	Name string `json:"name"`
}

// InspectParams are sandbox.inspect's: NameParams plus the checks inside a
// running sandbox that only an explicit `smith inspect` asks for, because
// they cost an exec on every call.
type InspectParams struct {
	Name   string `json:"name"`
	Checks bool   `json:"checks,omitempty"`
}

// StartParams tune sandbox.start and sandbox.resume.
type StartParams struct {
	Name    string `json:"name"`
	NoAgent bool   `json:"no_agent,omitempty"`
	// AuthProfile selects the credential profile for adapters that consume
	// one; it must be granted to the sandbox's project.
	AuthProfile string `json:"auth_profile,omitempty"`
	// NewConversation abandons the recorded conversation and starts a fresh
	// one. It is the way out of a sandbox whose first launch never produced
	// agent state, where resuming can only fail (T2 finding #75).
	NewConversation bool `json:"new_conversation,omitempty"`
	// Task replaces the sandbox's task text before the agent starts
	// (ADR-0015 Decision 3, M10b). It reaches the agent as the first prompt
	// of a new conversation; a resumed conversation keeps it for the next
	// fresh one. Empty leaves the recorded task alone.
	Task string `json:"task,omitempty"`
}

// DestroyParams tune sandbox.destroy. Purge requires Confirm to equal the
// sandbox ID returned by sandbox.purge_plan so that a typo in a name can
// never delete persistent data.
type DestroyParams struct {
	Name    string `json:"name"`
	Purge   bool   `json:"purge,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}

// OperationParams addresses an operation by ID.
type OperationParams struct {
	ID string `json:"id"`
}

// Access methods manage device keys, grants and the exported client
// configuration (handover chapters 15 to 18). Adding a key widens access and
// is a local operator action; listing, describing, revoking and
// disconnecting are also available to the remote operator, because reducing
// access from a laptop must work when a device is lost.
const (
	MethodAccessKeyAdd     = "access.key.add"
	MethodAccessKeyList    = "access.key.list"
	MethodAccessKeyRevoke  = "access.key.revoke"
	MethodAccessDescribe   = "access.describe"
	MethodAccessDisconnect = "access.disconnect"
)

// ADR-0016 F1: file transfer into and out of a sandbox. The bytes travel over
// SFTP through the sandbox's SSH alias; only the metadata of a finished
// transfer reaches the daemon, so that `smith inspect` can show what entered
// and left a sandbox outside git.
const (
	MethodSandboxTransferRecord = "sandbox.transfer.record"
)

// AccessKeyAddParams registers a device public key and its grants. Exactly
// one of Sandboxes or AllSandboxes must be given; AllSandboxes includes future
// sandboxes.
type AccessKeyAddParams struct {
	Device       string   `json:"device"`
	PublicKey    string   `json:"public_key"`
	Sandboxes    []string `json:"sandboxes,omitempty"`
	AllSandboxes bool     `json:"all_sandboxes,omitempty"`
	// RemoteControl registers an operator key for the smith-operator relay
	// instead of a sandbox access key (A37). Exclusive with the grants.
	RemoteControl bool `json:"remote_control,omitempty"`
}

// KeyScopeRemoteControl is the scope value of an operator key (matches the
// store scope of the same name).
const KeyScopeRemoteControl = "remote-control"

// AccessKey is one registered device key.
type AccessKey struct {
	ID          string    `json:"id"`
	Device      string    `json:"device"`
	KeyType     string    `json:"key_type"`
	Fingerprint string    `json:"fingerprint"`
	Scope       string    `json:"scope"`
	Sandboxes   []string  `json:"sandboxes,omitempty"`
	Revoked     bool      `json:"revoked"`
	CreatedAt   time.Time `json:"created_at"`
}

// AccessKeyRevokeParams revokes a device key by name. Disconnect asks the
// daemon to terminate live relay connections of every sandbox the key could
// reach; the result reports what was actually done.
type AccessKeyRevokeParams struct {
	Device     string `json:"device"`
	Disconnect bool   `json:"disconnect,omitempty"`
}

// AccessKeyRevokeResult reports the outcome of a revocation.
type AccessKeyRevokeResult struct {
	Device            string   `json:"device"`
	Generation        uint64   `json:"generation"`
	DisconnectedCount int      `json:"disconnected_count"`
	Disconnected      []string `json:"disconnected_sandboxes,omitempty"`
	Note              string   `json:"note"`
}

// AccessDisconnectParams terminates live ingress connections of a sandbox
// (sandbox-level lockdown, ADR-0001).
type AccessDisconnectParams struct {
	Name string `json:"name"`
}

// AccessDisconnectResult reports the lockdown outcome. Count is the number of
// relays that were signaled (one per running sandbox); the relay logs how
// many connections it actually closed, because the daemon never holds them.
type AccessDisconnectResult struct {
	Name  string `json:"name"`
	Count int    `json:"relays_signaled"`
	Note  string `json:"note"`
}

// AccessSandboxDescriptor is one sandbox's SSH access description: enough
// for the client to render its own ssh_config and known_hosts, never a
// ready-made configuration.
type AccessSandboxDescriptor struct {
	Name      string `json:"name"`
	SandboxID string `json:"sandbox_id"`
	// EndpointHost is the address the sandbox endpoint is bound to on the
	// workstation, always loopback behind the gateway.
	EndpointHost string `json:"endpoint_host,omitempty"`
	Port         int    `json:"port,omitempty"`
	User         string `json:"user"`
	HostKeyAlias string `json:"host_key_alias"`
	HostKeyLine  string `json:"host_key_line"`
	Running      bool   `json:"running"`
	Profile      string `json:"profile"`
	Workspace    string `json:"workspace,omitempty"`
}

// AccessDescribeResult is the full export used by ssh-config and remote sync.
type AccessDescribeResult struct {
	HostUUID       string                    `json:"host_uuid"`
	GatewayAccount string                    `json:"gateway_account"`
	GatewayHost    string                    `json:"gateway_host,omitempty"`
	GatewayPort    int                       `json:"gateway_port,omitempty"`
	Generation     uint64                    `json:"generation"`
	Sandboxes      []AccessSandboxDescriptor `json:"sandboxes"`
}

// AuthAddParams registers a profile together with its first credential. The
// method is sensitive: Secret is never journalled or logged.
type AuthAddParams struct {
	Alias string `json:"alias"`
	Kind  string `json:"kind"`
	// Protocol is the route protocol of a gateway added as --type gateway;
	// anthropic-gateway and openai-gateway imply theirs (ADR-0032 D1).
	Protocol     string            `json:"protocol,omitempty"`
	AccountLabel string            `json:"account_label,omitempty"`
	BaseURL      string            `json:"base_url,omitempty"`
	Upstream     string            `json:"upstream_declared,omitempty"`
	TrustDomain  string            `json:"trust_domain,omitempty"`
	Models       map[string]string `json:"models,omitempty"`
	// DisableExperimentalBetas makes every launch through the gateway set
	// CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1 (T-0027).
	DisableExperimentalBetas bool `json:"disable_experimental_betas,omitempty"`
	// GitForge carries the forge metadata of a git-forge profile
	// (ADR-0015 M10a); the token itself is Secret.
	GitForge *GitForgeParams `json:"git_forge,omitempty"`
	Secret   string          `json:"secret"`
	// SetDefault moves the global default of the profile's agent to the
	// new profile (ADR-0018 D10); without it the profile becomes the
	// default only when its agent has none.
	SetDefault bool `json:"set_default,omitempty"`
	// Credential is the form of a claude-subscription credential: login
	// (Secret is the login document the CLI read after `claude auth
	// login`) or setup-token (ADR-0026 D1). Empty means setup-token.
	Credential string `json:"credential,omitempty"`
	// FromHost marks a login taken over from the operator's host; smithd
	// refreshes it at once (ADR-0026 D2).
	FromHost bool `json:"from_host,omitempty"`
}

// AuthImportParams replaces the credential of a profile (sensitive).
type AuthImportParams struct {
	Alias  string `json:"alias"`
	Secret string `json:"secret"`
	// ExpiresAt records the expiry of the new token of a git-forge profile
	// (ADR-0015 M10a); other kinds leave it nil.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// AuthAliasParams names a profile.
type AuthAliasParams struct {
	Alias string `json:"alias"`
	// Force lets remove proceed although the profile is still referenced.
	Force bool `json:"force,omitempty"`
}

// AuthRenameParams renames a profile.
type AuthRenameParams struct {
	Alias    string `json:"alias"`
	NewAlias string `json:"new_alias"`
}

// AuthDefaultParams sets or clears the global default of an agent.
type AuthDefaultParams struct {
	Agent string `json:"agent"`
	Alias string `json:"alias,omitempty"`
}

// AuthMutationResult carries the profile view and the executions still
// running with an older secret generation or a now-disabled profile.
type AuthMutationResult struct {
	Profile          any   `json:"profile"`
	ActiveExecutions []any `json:"active_executions,omitempty"`
	// RestagedSandboxes names the running sandboxes whose staged git
	// credential was rewritten after a git-forge mutation (ADR-0015 M10a);
	// RestageErrors lists the ones where that failed, as "name: reason".
	RestagedSandboxes []string `json:"restaged_sandboxes,omitempty"`
	RestageErrors     []string `json:"restage_errors,omitempty"`
}

// ProjectAddParams registers a trusted project.
type ProjectAddParams struct {
	Name        string `json:"name"`
	TrustDomain string `json:"trust_domain,omitempty"`
	// Repos is the ordered repository list (ADR-0015 Decision 1, M10b),
	// already normalized by the client; the daemon validates it again.
	Repos []ProjectRepo `json:"repos,omitempty"`
	// NoRepoLimit lifts repos.MaxRepos for this list (--no-repo-limit).
	NoRepoLimit bool `json:"no_repo_limit,omitempty"`
	// RequiresWorkflows declares that the project's git token must carry
	// the Workflows permission (ADR-0015 M10a).
	RequiresWorkflows bool `json:"requires_workflows,omitempty"`
}

// ProjectSetParams changes a project's create defaults (ADR-0018 D2). A nil
// field is left alone; Unset clears the named fields (agent, model,
// setup, profile, terminal, egress, memory-max, rotation, auto-continue,
// rotation-strategy).
// MemoryMax is in bytes.
type ProjectSetParams struct {
	Name      string  `json:"name"`
	Agent     *string `json:"agent,omitempty"`
	Model     *string `json:"model,omitempty"`
	Setup     *string `json:"setup,omitempty"`
	Profile   *string `json:"profile,omitempty"`
	Terminal  *string `json:"terminal,omitempty"`
	Egress    *string `json:"egress,omitempty"`
	MemoryMax *int64  `json:"memory_max,omitempty"`
	// Rotation, AutoContinue and RotationStrategy set the project's
	// account rotation (ADR-0026 D8).
	Rotation         *bool    `json:"rotation,omitempty"`
	AutoContinue     *bool    `json:"auto_continue,omitempty"`
	RotationStrategy *string  `json:"rotation_strategy,omitempty"`
	Unset            []string `json:"unset,omitempty"`
	// ExpectRevision is as for ProjectGrantParams.
	ExpectRevision int `json:"expect_revision,omitempty"`
	// ExpectSettings is the project's create defaults and account rotation
	// as the caller read them when it decided; when the project has other
	// ones now, nothing is changed and the call is refused
	// (project.CodeProjectChanged). Nil expects nothing.
	ExpectSettings *ProjectSettings `json:"expect_settings,omitempty"`
}

// ProjectSettings is what ProjectSetParams.ExpectSettings compares: a
// project's create defaults and its account rotation, as a project view
// shows them (MemoryMax in bytes).
type ProjectSettings struct {
	Agent            string `json:"agent,omitempty"`
	Model            string `json:"model,omitempty"`
	Egress           string `json:"egress,omitempty"`
	Profile          string `json:"profile,omitempty"`
	Setup            string `json:"setup,omitempty"`
	Terminal         string `json:"terminal,omitempty"`
	MemoryMax        int64  `json:"memory_max,omitempty"`
	Rotation         bool   `json:"rotation"`
	AutoContinue     bool   `json:"auto_continue"`
	RotationStrategy string `json:"rotation_strategy"`
}

// ProjectNameParams names a project.
type ProjectNameParams struct {
	Name string `json:"name"`
}

// ProjectGrantParams grants or revokes a profile for an agent of a project.
type ProjectGrantParams struct {
	Name    string `json:"name"`
	Agent   string `json:"agent"`
	Alias   string `json:"alias"`
	Default bool   `json:"default,omitempty"`
	// ExpectRevision is the policy revision of the project the caller
	// decided on; when the project has another, nothing is changed and the
	// call is refused (project.CodeProjectChanged). 0 expects nothing.
	ExpectRevision int `json:"expect_revision,omitempty"`
	// ExpectProfileID and ExpectProfileRevision are the id and the
	// metadata revision of the profile Alias named when the caller
	// decided; when the alias names another profile now, or its metadata
	// changed, nothing is changed and the call is refused
	// (project.CodeProfileChanged). Empty and 0 expect nothing.
	ExpectProfileID       string `json:"expect_profile_id,omitempty"`
	ExpectProfileRevision int    `json:"expect_profile_revision,omitempty"`
}

// ProjectApplyParams approves a repo config snapshot (`.smith.yaml` bytes).
type ProjectApplyParams struct {
	Name   string `json:"name"`
	Config string `json:"config"`
	// ExpectRevision is as for ProjectGrantParams.
	ExpectRevision int `json:"expect_revision,omitempty"`
}

// ProjectExplainParams runs the resolver for a project and agent.
type ProjectExplainParams struct {
	Name     string `json:"name"`
	Agent    string `json:"agent"`
	Explicit string `json:"explicit,omitempty"`
}

// AgentRotationParams set a sandbox's own account rotation (ADR-0026 D8):
// "on", "off", or "project" to follow the project.
type AgentRotationParams struct {
	Name    string `json:"name"`
	Setting string `json:"setting"`
}

// AgentSwitchParams change the auth profile of the primary agent.
type AgentSwitchParams struct {
	Name    string `json:"name"`
	Profile string `json:"profile,omitempty"`
	Default bool   `json:"default,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
	Force   bool   `json:"force,omitempty"`
	Resume  bool   `json:"resume,omitempty"`
}

// GCParams tune garbage collection.
type GCParams struct {
	Apply bool `json:"apply,omitempty"`
}

// LegacyInstanceResult is system.legacy's answer: how many containers and
// volumes still carry the instance label from before the daemon passed its
// host uuid to the backend (T-0019). Images are never counted: they carry
// the label of the daemon that built them. Supported is false when the
// backend cannot count them.
type LegacyInstanceResult struct {
	Supported  bool `json:"supported"`
	Containers int  `json:"containers"`
	Volumes    int  `json:"volumes"`
}

// ManagedSettingsParams asks about the managed settings of the configured
// image; Deep also lists the files under /etc/claude-code in a throwaway
// container of the image.
type ManagedSettingsParams struct {
	Deep bool `json:"deep,omitempty"`
}

// ManagedSettingsResult is system.managed-settings' answer. Label is the
// digest the full build recorded for managed-settings.json, empty on a
// build from before the label; Files are the regular files under
// /etc/claude-code and its drop-in directory when Deep was asked.
// Supported is false when the backend cannot read image labels.
type ManagedSettingsResult struct {
	Supported bool     `json:"supported"`
	Image     string   `json:"image,omitempty"`
	ImageID   string   `json:"image_id,omitempty"`
	Label     string   `json:"label,omitempty"`
	Deep      bool     `json:"deep,omitempty"`
	Files     []string `json:"files,omitempty"`
}

// LogsParams request bounded runtime logs of a sandbox.
type LogsParams struct {
	Name  string `json:"name"`
	Limit int64  `json:"limit,omitempty"`
}

// LogsResult carries the redacted runtime output.
type LogsResult struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

// EgressLogParams request the egress audit records of a sandbox. The
// result is sandbox.EgressLog.
type EgressLogParams struct {
	Name string `json:"name"`
	// Since is the start of the window, RFC 3339. Empty means the start of
	// the sandbox's latest run, or with All the whole log.
	Since string `json:"since,omitempty"`
	All   bool   `json:"all,omitempty"`
	// After keeps only records newer than this RFC 3339 timestamp, the one
	// of the last record a following client has seen.
	After string `json:"after,omitempty"`
	// Denied keeps only the requests the proxy refused.
	Denied bool `json:"denied,omitempty"`
	// Limit is how many of the newest records to return: zero means the
	// daemon's default, a negative value none (the destinations only).
	Limit int `json:"limit,omitempty"`
}

// ExportParams request a portable archive of a stopped sandbox. The archive
// travels base64-encoded in the result so that it goes through the same
// authorized control channel as every other operation.
type ExportParams struct {
	Name         string `json:"name"`
	IncludeCache bool   `json:"include_cache,omitempty"`
	// Download leaves the archive in a blob download instead of the
	// result, for an archive of any size (finding #86). Without it the
	// archive travels in the result, which fits only a nearly empty
	// sandbox.
	Download bool `json:"download,omitempty"`
}

// ExportResult carries the manifest and the archive: its bytes, or with
// ExportParams.Download the download that holds them.
type ExportResult struct {
	Manifest any           `json:"manifest"`
	Archive  []byte        `json:"archive,omitempty"`
	Download *BlobDownload `json:"download,omitempty"`
}

// BlobDownload names a download, its size and SHA-256, and the chunk size
// blob.download.chunk returns.
type BlobDownload struct {
	DownloadID string `json:"download_id"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	ChunkBytes int    `json:"chunk_bytes"`
}

// BlobChunkBytes bounds one chunk of a blob transfer so that its base64
// form plus the JSON envelope stay well under the protocol's line limit.
const BlobChunkBytes = 512 << 10

// BlobUploadBeginParams open an upload: its size and SHA-256, both checked
// at the commit.
type BlobUploadBeginParams struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// BlobUploadBeginResult names the upload and the chunk size to use.
type BlobUploadBeginResult struct {
	UploadID   string `json:"upload_id"`
	ChunkBytes int    `json:"chunk_bytes"`
}

// BlobUploadChunkParams carry one sequential piece of an upload.
type BlobUploadChunkParams struct {
	UploadID string `json:"upload_id"`
	Offset   int64  `json:"offset"`
	Data     []byte `json:"data"`
}

// BlobUploadChunkResult reports how much the daemon holds so far.
type BlobUploadChunkResult struct {
	Received int64 `json:"received"`
}

// BlobUploadParams name an upload to commit or abort.
type BlobUploadParams struct {
	UploadID string `json:"upload_id"`
}

// BlobDownloadChunkParams ask for the chunk of a download at Offset.
type BlobDownloadChunkParams struct {
	DownloadID string `json:"download_id"`
	Offset     int64  `json:"offset"`
}

// BlobDownloadChunkResult is up to BlobChunkBytes of the download.
type BlobDownloadChunkResult struct {
	Data []byte `json:"data"`
}

// BlobDownloadParams name a download to end.
type BlobDownloadParams struct {
	DownloadID string `json:"download_id"`
}

// UpgradeParams re-point a sandbox at a new image. Without Apply the call is
// a preflight and touches nothing.
type UpgradeParams struct {
	Name     string `json:"name"`
	Image    string `json:"image,omitempty"`
	Apply    bool   `json:"apply,omitempty"`
	NoBackup bool   `json:"no_backup,omitempty"`
	NoAgent  bool   `json:"no_agent,omitempty"`
}

// ImageChunkBytes bounds one image chunk so that its base64 form plus the
// JSON envelope stay well under the control protocol's line limit.
const ImageChunkBytes = 512 << 10

// ImageKindVM marks an upload as a guest image bundle of the VM backend
// (ADR-0037 D2): a tar of the build directory smith-imagebuild vm wrote,
// stored by smithd under its state directory instead of being loaded into
// Docker. An empty kind is a `docker save` archive.
const ImageKindVM = "vm"

// ImageImportBeginParams open an upload: the archive size and its SHA-256,
// both verified before anything is loaded.
type ImageImportBeginParams struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Source string `json:"source,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// ImageImportBeginResult names the upload and the chunk size to use.
type ImageImportBeginResult struct {
	UploadID   string `json:"upload_id"`
	ChunkBytes int    `json:"chunk_bytes"`
}

// ImageImportChunkParams carry one sequential piece of the archive.
type ImageImportChunkParams struct {
	UploadID string `json:"upload_id"`
	Offset   int64  `json:"offset"`
	Data     []byte `json:"data"`
}

// ImageImportChunkResult reports how much the daemon holds so far.
type ImageImportChunkResult struct {
	Received int64 `json:"received"`
}

// ImageImportCommitParams finish the upload and load the image.
type ImageImportCommitParams struct {
	UploadID string `json:"upload_id"`
}

// ImageImportResult is what the daemon loaded and how it resolves.
type ImageImportResult struct {
	Refs    []string          `json:"refs"`
	Digests map[string]string `json:"digests"`
	Bytes   int64             `json:"bytes"`
	SHA256  string            `json:"sha256"`
	// Tagged is true when the daemon already had every image of the
	// archive and only moved the tags instead of loading it (T-0003).
	Tagged bool `json:"tagged,omitempty"`
}

// ImageImportAbortParams discard an upload.
type ImageImportAbortParams struct {
	UploadID string `json:"upload_id"`
}

// ImageStatusParams name the image reference to look up on the runtime
// daemon.
type ImageStatusParams struct {
	Ref string `json:"ref"`
}

// ImageStatusResult reports whether the reference resolves there and, when
// it does, the immutable reference sandboxes would pin and what the full
// build under it was built from.
type ImageStatusResult struct {
	Ref     string `json:"ref"`
	Present bool   `json:"present"`
	Digest  string `json:"digest,omitempty"`
	// FullBuild is the image ID of the full build under Ref: Ref's own
	// image, or the one a refreshed image names in smith.image.refresh-of.
	// It is empty from a smithd that predates it, or on a backend that
	// cannot read labels.
	FullBuild string `json:"full_build,omitempty"`
	// Inputs are the full build's smith.image.inputs labels (T-0003), none
	// for an image built before images recorded them.
	Inputs map[string]string `json:"inputs,omitempty"`
	// Kind is ImageKindVM when the reference resolved in the guest image
	// store of the VM backend rather than on the container daemon.
	Kind string `json:"kind,omitempty"`
}

// ImageRefreshParams start an image refresh; Check stops after resolving and
// verifying. ToolsOnly builds the VM backend's tools generation from the
// resolved releases and leaves the container image and the refresh record
// alone: `smith install` asks for it when the backend has no generation
// yet (ADR-0037 D7). Check wins when both are set.
type ImageRefreshParams struct {
	Check     bool `json:"check,omitempty"`
	ToolsOnly bool `json:"tools_only,omitempty"`
}

// ImageRefreshResult is what the refresh found per component and, without
// Check, whether it built a new image for Ref.
type ImageRefreshResult struct {
	Ref        string                  `json:"ref"`
	Components []ImageRefreshComponent `json:"components"`
	// Built is true when Ref now names a new image, ImageID.
	Built   bool   `json:"built,omitempty"`
	ImageID string `json:"image_id,omitempty"`
	// Tools is the VM backend's tools generation of this refresh (ADR-0037
	// D7); nil while the backend is off or on --check.
	Tools *ToolsGenerationResult `json:"tools,omitempty"`
}

// ToolsGenerationResult says what the refresh did to the tools generation
// of the VM backend: Built when a new generation now is current, otherwise
// Generation names the one that already held these executables; Error
// says why none could be made.
type ToolsGenerationResult struct {
	Generation string            `json:"generation,omitempty"`
	Built      bool              `json:"built,omitempty"`
	Components map[string]string `json:"components,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// ToolsGenerationStatus is the current tools generation of the VM backend.
type ToolsGenerationStatus struct {
	Generation string            `json:"generation"`
	CreatedAt  time.Time         `json:"created_at"`
	Components map[string]string `json:"components"`
}

// ImageRefreshComponent is one component's outcome. Current is the version
// in the image sandboxes get now and Target the one a refreshed image has;
// State is current, newer, waiting, frozen or failed. Version, PublishedAt
// and Verified describe the release behind Target when it is not the full
// build's.
type ImageRefreshComponent struct {
	Component   string     `json:"component"`
	Floor       string     `json:"floor"`
	Current     string     `json:"current"`
	Target      string     `json:"target"`
	State       string     `json:"state"`
	Detail      string     `json:"detail,omitempty"`
	Version     string     `json:"version,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	Verified    string     `json:"verified,omitempty"`
}

// ImageRefreshStatus is the image refresh as smithd sees it now.
type ImageRefreshStatus struct {
	Enabled bool   `json:"enabled"`
	Window  string `json:"window"`
	Ref     string `json:"ref"`
	ImageID string `json:"image_id,omitempty"`
	// BaseID is the full build under a refreshed image; equal to ImageID
	// when the image was never refreshed.
	BaseID string `json:"base_id,omitempty"`
	// AptSnapshot is the Ubuntu archive snapshot the full build installed
	// its apt packages from (T-0023); empty when it used the live archive.
	AptSnapshot string     `json:"apt_snapshot,omitempty"`
	RefreshedAt *time.Time `json:"refreshed_at,omitempty"`
	// ImageError says why the image could not be read.
	ImageError string                    `json:"image_error,omitempty"`
	Components []ImageRefreshStatusEntry `json:"components"`
	// PolicyError says why the lock and the configuration give no policy.
	PolicyError string     `json:"policy_error,omitempty"`
	LastAttempt *time.Time `json:"last_attempt,omitempty"`
	LastSuccess *time.Time `json:"last_success,omitempty"`
	LastResult  string     `json:"last_result,omitempty"`
	LastTrigger string     `json:"last_trigger,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastChanges string     `json:"last_changes,omitempty"`
	NextRun     *time.Time `json:"next_run,omitempty"`
	// FailingSince is the first of the refreshes that have failed or been
	// partial since the last full success.
	FailingSince *time.Time `json:"failing_since,omitempty"`
	// OlderSandboxes counts the sandboxes of Ref that run an older image
	// than the one Ref names now.
	OlderSandboxes int `json:"older_sandboxes"`
	// Tools is the current tools generation of the VM backend (ADR-0037
	// D7); nil while the backend is off, ToolsError says why there is none.
	Tools      *ToolsGenerationStatus `json:"tools,omitempty"`
	ToolsError string                 `json:"tools_error,omitempty"`
}

// ImageRefreshStatusEntry is one component's policy and versions.
type ImageRefreshStatusEntry struct {
	Component  string `json:"component"`
	Floor      string `json:"floor"`
	Base       string `json:"base,omitempty"`
	Current    string `json:"current,omitempty"`
	Follow     bool   `json:"follow"`
	Channel    string `json:"channel,omitempty"`
	MinAge     string `json:"min_age,omitempty"`
	Configured bool   `json:"configured,omitempty"`
}

// ImportParams restore a sandbox from an export archive.
type ImportParams struct {
	// Archive is the archive itself, which fits only a nearly empty
	// sandbox; UploadID names a committed blob upload that holds it
	// instead (finding #86). A dry run leaves the upload for the import
	// that follows; an import uses it up.
	Archive  []byte `json:"archive,omitempty"`
	UploadID string `json:"upload_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Adapter  string `json:"adapter,omitempty"`
	// Project overrides the project the archive names.
	Project string `json:"project,omitempty"`
	DryRun  bool   `json:"dry_run,omitempty"`
	// Profile overrides the exported trust profile (ADR-0037 D8: `vm`).
	Profile string `json:"profile,omitempty"`
}

// ProjectRepo is one repository of a project on the wire (ADR-0015 M10b).
type ProjectRepo struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// ProjectRepoAddParams appends one repository to a project; Primary makes it
// the primary instead of the current one.
type ProjectRepoAddParams struct {
	Name string      `json:"name"`
	Repo ProjectRepo `json:"repo"`
}

// ProjectRepoRemoveParams removes one repository of a project by its layout
// name. Removing the primary makes the first remaining repository primary.
type ProjectRepoRemoveParams struct {
	Name     string `json:"name"`
	RepoName string `json:"repo_name"`
}

// GitForgeParams is the forge metadata of a git-forge profile as the CLI
// sends it with auth.add (ADR-0015 M10a). The CLI has already derived the
// forge, the username and the owner and verified push access; the daemon
// validates the shape again and checks the host against the egress
// allowlist. Repos are "owner/name", Permissions are "key=level".
type GitForgeParams struct {
	Host        string    `json:"host"`
	Forge       string    `json:"forge,omitempty"`
	Owner       string    `json:"owner,omitempty"`
	Username    string    `json:"username,omitempty"`
	Repos       []string  `json:"repos,omitempty"`
	Permissions []string  `json:"permissions,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
	// GitName and GitEmail are the profile's commit identity (ADR-0021
	// D1); both empty for none.
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	// NoSigning leaves the profile without a commit signing key (ADR-0035
	// D1); by default a github or gitlab profile gets one.
	NoSigning bool `json:"no_signing,omitempty"`
}

// AuthSetParams changes the metadata of a profile (ADR-0021 D2): the git
// identity of a git-forge profile, set with both fields or cleared.
type AuthSetParams struct {
	Alias            string `json:"alias"`
	GitName          string `json:"git_name,omitempty"`
	GitEmail         string `json:"git_email,omitempty"`
	ClearGitIdentity bool   `json:"clear_git_identity,omitempty"`
	// Signing makes (true) or removes (false) the commit signing key of a
	// git-forge profile (ADR-0035 D1).
	Signing *bool `json:"signing,omitempty"`
	// SigningKeyID records that the CLI registered the profile's signing
	// key on the forge account under this id (ADR-0035 D2).
	SigningKeyID string `json:"signing_key_id,omitempty"`
	// Rotation turns a login profile in or out of account rotation
	// (ADR-0026 D8).
	Rotation *bool `json:"rotation,omitempty"`
	// DisableExperimentalBetas turns the experimental betas of a gateway
	// route off (true) or on (false) (T-0027).
	DisableExperimentalBetas *bool `json:"disable_experimental_betas,omitempty"`
}

// AuthRouteParams names a route of a gateway profile by protocol (ADR-0032
// D1). For auth.route.add the base URL and the model map are required; for
// auth.route.set each field is optional and nil leaves the route's value;
// auth.route.remove reads only Alias and Protocol.
type AuthRouteParams struct {
	Alias                    string            `json:"alias"`
	Protocol                 string            `json:"protocol"`
	BaseURL                  *string           `json:"base_url,omitempty"`
	Upstream                 *string           `json:"upstream_declared,omitempty"`
	Models                   map[string]string `json:"models,omitempty"`
	DisableExperimentalBetas *bool             `json:"disable_experimental_betas,omitempty"`
}

// AuthCheckParams runs the local checks of a profile and, with Probe, the
// one network call to a gateway route (T-0027).
type AuthCheckParams struct {
	Alias string `json:"alias"`
	Probe bool   `json:"probe,omitempty"`
}

// AuthGatewayModelsParams asks a gateway which models a key may use, before
// a profile exists; the secret travels like at auth.add and is not stored.
type AuthGatewayModelsParams struct {
	BaseURL string `json:"base_url"`
	Secret  string `json:"secret"`
}

// AuthGatewayModelsResult is the sorted model list.
type AuthGatewayModelsResult struct {
	Models []string `json:"models"`
}

// Transfer directions and transports as recorded in the registry.
const (
	TransferDirectionPut     = "put"
	TransferDirectionGet     = "get"
	TransferTransportSSH     = "ssh"
	TransferTransportControl = "control"
	// MaxTransferItems bounds one record call so that a recursive transfer
	// of a large tree is split into several calls well under the control
	// line limit.
	MaxTransferItems = 500
)

// SandboxTransferItem is the metadata of one transferred file: the sandbox
// path, the base name on the host side (never a host path), its size and
// SHA-256. The CLI computes all of it locally.
type SandboxTransferItem struct {
	RemotePath string `json:"remote_path"`
	LocalName  string `json:"local_name"`
	Bytes      int64  `json:"bytes"`
	SHA256     string `json:"sha256"`
}

// SandboxTransferRecordParams record the files of one finished transfer.
// Content never travels here; the method exists so that `smith inspect`
// shows what entered and left a sandbox outside git (ADR-0016).
type SandboxTransferRecordParams struct {
	Name      string                `json:"name"`
	Direction string                `json:"direction"`
	Transport string                `json:"transport"`
	Items     []SandboxTransferItem `json:"items"`
}

// SandboxTransferRecordResult reports what was recorded.
type SandboxTransferRecordResult struct {
	SandboxID string   `json:"sandbox_id"`
	Recorded  int      `json:"recorded"`
	IDs       []string `json:"ids"`
}

// SetupPublishParams propose a revision of an agent setup (ADR-0025). The
// revision travels as the JSON form of agentsetup.Revision; the daemon
// validates it and never trusts the client's view of what is allowed.
type SetupPublishParams struct {
	Origin   string          `json:"origin"`
	Mode     string          `json:"mode"`
	Revision json.RawMessage `json:"revision"`
}

// SetupBlobPiece is a sequential piece of one blob of a setup revision.
type SetupBlobPiece struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Data   []byte `json:"data"`
}

// SetupBlobParams carry pieces of one or more blobs; their data together is
// bounded by agentsetup.BlobBatchBytes.
type SetupBlobParams struct {
	Pieces []SetupBlobPiece `json:"pieces"`
}

// SetupShowParams name a setup; Files adds the current revision's file list.
type SetupShowParams struct {
	Name  string `json:"name"`
	Files bool   `json:"files,omitempty"`
}

// SetupDefaultParams set the default setup of new sandboxes; an empty name
// clears it.
type SetupDefaultParams struct {
	Name string `json:"name"`
}

// SetupRemoveParams remove a setup; Force unbinds the sandboxes that use it.
type SetupRemoveParams struct {
	Name  string `json:"name"`
	Force bool   `json:"force,omitempty"`
}

// SetupBindParams give an existing sandbox a setup (NAME or NAME@REV); an
// empty Setup removes the sandbox's setup. It applies from the next start.
type SetupBindParams struct {
	Sandbox string `json:"sandbox"`
	Setup   string `json:"setup"`
}

// SetupOAuthParams carry a completed OAuth login for an MCP server of a
// setup (ADR-0025 D10). The tokens and the client secret go to the secret
// store and never come back; list and remove use Setup and Server only.
type SetupOAuthParams struct {
	Setup         string    `json:"setup"`
	Server        string    `json:"server,omitempty"`
	URL           string    `json:"url,omitempty"`
	Resource      string    `json:"resource,omitempty"`
	Issuer        string    `json:"issuer,omitempty"`
	TokenEndpoint string    `json:"token_endpoint,omitempty"`
	ClientID      string    `json:"client_id,omitempty"`
	ClientSecret  string    `json:"client_secret,omitempty"`
	AuthMethod    string    `json:"auth_method,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	AccessToken   string    `json:"access_token,omitempty"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	ExpiresAt     time.Time `json:"expires_at,omitzero"`
}

// SetupSecretParams name a secret of a setup; Value is set only to store a
// value and never comes back.
type SetupSecretParams struct {
	Setup string `json:"setup"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
}
