package services

import "time"

// The types of the configuration screens. Like every type of this package
// they are written for the window: no map, no type of another package, and
// no field that could hold a credential. A credential travels the other
// way only, as a field of an input type (NewProfileInput.Secret,
// SetupSecretInput.Value), and no method returns one.

// ProjectView is a project on the Projects screen.
type ProjectView struct {
	Name              string             `json:"name"`
	TrustDomain       string             `json:"trustDomain"`
	RequiresWorkflows bool               `json:"requiresWorkflows"`
	Defaults          ProjectDefaultsRow `json:"defaults"`
	Grants            []ProjectGrantRow  `json:"grants"`
	Repos             []ProjectRepoRow   `json:"repos"`
	Sandboxes         int                `json:"sandboxes"`
	// Rotation says whether account rotation is on for the project, and
	// RotationPool which claude.ai logins it moves between. AutoContinue
	// and Strategy are how it rotates when it is on; the daemon reports
	// its defaults for a project that never set them.
	Rotation     bool     `json:"rotation"`
	AutoContinue bool     `json:"autoContinue"`
	Strategy     string   `json:"strategy"`
	RotationPool []string `json:"rotationPool"`
	// RepoConfig is the repository configuration the operator approved
	// for the project; nil when none was.
	RepoConfig *RepoConfigView `json:"repoConfig"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	// Notes are what the last change wants the person to read.
	Notes []string `json:"notes" redact:"secrets"`
}

// RepoConfigView is the approved `.smith.yaml` of a project: what the
// repository asks for. It grants nothing; only a grant of the host does.
type RepoConfigView struct {
	Agents []RepoAgentRow `json:"agents"`
	// Setup is the agent setup the repository suggests for its sandboxes.
	Setup string `json:"setup"`
}

// RepoAgentRow is what a repository asks for one agent.
type RepoAgentRow struct {
	Agent string `json:"agent"`
	// Profile is the auth profile the repository asks for.
	Profile string `json:"profile"`
	// Narrowed says that the file limits the choice to Allowed, which may
	// be empty: then it allows nothing.
	Narrowed bool     `json:"narrowed"`
	Allowed  []string `json:"allowed"`
	// Switch are the profiles it names for a switch.
	Switch []string `json:"switch"`
}

// ProjectRotationInput sets the account rotation of a project. Setting is
// "on", "off", or "unset" to remove what the project said; AutoContinue
// and Strategy apply with "on".
type ProjectRotationInput struct {
	Project      string `json:"project"`
	Setting      string `json:"setting"`
	AutoContinue bool   `json:"autoContinue"`
	Strategy     string `json:"strategy"`
}

// ProjectRotationSet says how a change of a project's rotation ended.
type ProjectRotationSet struct {
	// Changed is false when the person declined to turn it on.
	Changed bool        `json:"changed"`
	Project ProjectView `json:"project"`
}

// ExplainStep is one rule the resolver went through.
type ExplainStep struct {
	Rule      string `json:"rule"`
	Candidate string `json:"candidate"`
	Outcome   string `json:"outcome"`
}

// ExplainView says how the auth profile of an agent of a project would be
// chosen: what the host granted, what the repository narrowed it to, the
// rules in order, and the profile that comes out, or why none does.
type ExplainView struct {
	Agent       string        `json:"agent"`
	Project     string        `json:"project"`
	HostGrants  []string      `json:"hostGrants"`
	GitForge    []string      `json:"gitForge"`
	RepoAllowed []string      `json:"repoAllowed"`
	Effective   []string      `json:"effective"`
	Steps       []ExplainStep `json:"steps"`
	// Selected is the profile a new sandbox would run under; empty when
	// the resolution fails, and Problem says why.
	Selected string   `json:"selected"`
	Source   string   `json:"source"`
	Problem  string   `json:"problem"`
	Switch   []string `json:"switch"`
	Warnings []string `json:"warnings" redact:"secrets"`
}

// ProjectDefaultsRow is what a sandbox of a project gets when its create
// does not say otherwise. MemoryMax is in bytes, zero for none.
type ProjectDefaultsRow struct {
	Agent     string `json:"agent"`
	Model     string `json:"model"`
	Setup     string `json:"setup"`
	Profile   string `json:"profile"`
	Terminal  string `json:"terminal"`
	Egress    string `json:"egress"`
	MemoryMax int64  `json:"memoryMax"`
}

// ProjectGrantRow is one auth profile granted to a project for an agent.
type ProjectGrantRow struct {
	Agent   string `json:"agent"`
	Profile string `json:"profile"`
	Default bool   `json:"default"`
	Enabled bool   `json:"enabled"`
	Stale   bool   `json:"stale"`
}

// ProjectRepoRow is one repository of a project.
type ProjectRepoRow struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref"`
	Primary bool   `json:"primary"`
}

// ProjectDefaultsInput names the defaults of a project the person changed
// in the form, and only those.
type ProjectDefaultsInput struct {
	Project string          `json:"project"`
	Changes []DefaultChange `json:"changes"`
}

// DefaultMemoryMax is the Field of the memory limit; the other fields are
// agent, model, setup, profile, terminal and egress.
const DefaultMemoryMax = "memory-max"

// DefaultChange is one changed default: Field under the name the CLI gives
// it, and its new Value, empty to remove the setting. The memory limit is a
// size as the configuration writes it ("8GiB", "1536MiB").
type DefaultChange struct {
	Field string `json:"field"`
	Value string `json:"value"`
}

// ProjectRepoInput is a repository to add to a project.
type ProjectRepoInput struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Ref     string `json:"ref"`
	Primary bool   `json:"primary"`
}

// ProfileView is an auth profile on the Auth profiles screen: who it is
// and whether it works, never its credential.
type ProfileView struct {
	Alias        string `json:"alias"`
	Kind         string `json:"kind"`
	Type         string `json:"type"`
	AccountLabel string `json:"accountLabel"`
	// Identity says whether the account behind the profile was verified.
	Identity string `json:"identity"`
	Enabled  bool   `json:"enabled"`
	// CredentialAvailable is false when the profile exists and its
	// credential cannot be read.
	CredentialAvailable bool           `json:"credentialAvailable"`
	Routes              []ProfileRoute `json:"routes"`
	Agents              []string       `json:"agents"`
	DefaultFor          []string       `json:"defaultFor"`
	Grants              int            `json:"grants"`
	BoundSandboxes      int            `json:"boundSandboxes"`
	// Account describes the login behind a subscription profile.
	Account      string `json:"account"`
	Organization string `json:"organization"`
	Subscription string `json:"subscription"`
	LoginState   string `json:"loginState"`
	LoginProblem string `json:"loginProblem" redact:"secrets"`
	// StoredAs says what the profile holds on the daemon ("login",
	// "codex-login", "setup-token", empty for a key): a login is replaced by
	// signing in again, everything else by pasting a new one.
	StoredAs string `json:"storedAs"`
	// RotationKnown is true for a login that can take part in account
	// rotation; Rotation says whether it does.
	RotationKnown bool      `json:"rotationKnown"`
	Rotation      bool      `json:"rotation"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	Notes         []string  `json:"notes" redact:"secrets"`
	// Forge describes a git-forge profile; nil for every other kind.
	Forge *ForgeView `json:"forge"`
}

// ForgeView is what a git-forge profile says about its forge credential:
// where it works, what it was asked for and when it ends. The credential
// itself is on the daemon and nowhere in this type.
type ForgeView struct {
	Host        string    `json:"host"`
	Forge       string    `json:"forge"`
	Owner       string    `json:"owner"`
	Username    string    `json:"username"`
	Repos       []string  `json:"repos"`
	Permissions []string  `json:"permissions"`
	ExpiresAt   time.Time `json:"expiresAt"`
	// DaysLeft, Expired and ExpiresSoon are worked out on the Go side: the
	// window reads no clock.
	DaysLeft    int  `json:"daysLeft"`
	Expired     bool `json:"expired"`
	ExpiresSoon bool `json:"expiresSoon"`
	// GitName and GitEmail are the identity the sandbox's commits carry in
	// repositories on Host; both empty for none.
	GitName  string `json:"gitName"`
	GitEmail string `json:"gitEmail"`
	// Signing says the profile has a commit signing key, with its
	// fingerprint and public line. SigningRegistered says Smith registered
	// it on the forge account; when it did not, SigningPage is the account
	// page where the person adds the public line by hand.
	Signing            bool   `json:"signing"`
	SigningFingerprint string `json:"signingFingerprint"`
	SigningPublicKey   string `json:"signingPublicKey"`
	SigningRegistered  bool   `json:"signingRegistered"`
	SigningPage        string `json:"signingPage"`
}

// ForgeInput is what the person says about the forge credential they are
// about to create, before it exists.
type ForgeInput struct {
	Alias string `json:"alias"`
	// Host is "github", "gitlab" or the host name of a self-hosted forge.
	Host string `json:"host"`
	// Forge is the forge kind of a self-hosted host (github, gitlab,
	// generic); empty derives it from the host.
	Forge string `json:"forge"`
	// Username is what git sends next to the credential; empty takes the
	// forge's convention.
	Username string `json:"username"`
	// Repos are clone URLs of the repositories the credential must reach.
	Repos []string `json:"repos"`
	// Days is the lifetime to ask the forge for; zero takes the default.
	Days           int  `json:"days"`
	AllowWorkflows bool `json:"allowWorkflows"`
	Signing        bool `json:"signing"`
}

// ForgePlanView is what the application derived from a ForgeInput: the
// page of the forge where the credential is created and what to do there.
type ForgePlanView struct {
	Host        string   `json:"host"`
	Forge       string   `json:"forge"`
	Username    string   `json:"username"`
	Owner       string   `json:"owner"`
	Repos       []string `json:"repos"`
	Days        int      `json:"days"`
	Permissions []string `json:"permissions"`
	// PageURL is the forge's page with the form prefilled; empty for a
	// generic forge, which has none. The window shows it and asks the Go
	// side to open it; it does not navigate there itself.
	PageURL     string   `json:"pageUrl"`
	Signing     bool     `json:"signing"`
	Instruction string   `json:"instruction"`
	Notes       []string `json:"notes"`
}

// ForgeAddInput stores a git-forge profile. Secret is the credential the
// forge showed once; it goes to the forge for the checks and to the daemon,
// and is not kept by this application.
type ForgeAddInput struct {
	Request ForgeInput `json:"request"`
	Secret  string     `json:"secret"`
	// GitName and GitEmail are the profile's commit identity; both empty
	// for none.
	GitName  string `json:"gitName"`
	GitEmail string `json:"gitEmail"`
}

// ForgeAdded is the outcome of storing a git-forge profile: the profile,
// what each step said, and what is left for the person to do by hand.
type ForgeAdded struct {
	Profile ProfileView `json:"profile"`
	Notes   []string    `json:"notes" redact:"secrets"`
	// SigningStep says where the commit signing key has to be added by
	// hand, on SigningPage, as the line SigningPublicKey. All empty when
	// the key was registered or the profile has none.
	SigningStep      string `json:"signingStep"`
	SigningPage      string `json:"signingPage"`
	SigningPublicKey string `json:"signingPublicKey"`
}

// ProfileRoute is one route of a gateway profile.
type ProfileRoute struct {
	Protocol string        `json:"protocol"`
	BaseURL  string        `json:"baseUrl"`
	Upstream string        `json:"upstream"`
	Models   []ModelChoice `json:"models"`
	// DisableBetas says that Claude Code sends none of its experimental
	// beta fields through the route.
	DisableBetas bool `json:"disableBetas"`
}

// RouteProtocol is a protocol a gateway profile can have a route for: the
// agent it serves and the roles its model map has to fill.
type RouteProtocol struct {
	Protocol string   `json:"protocol"`
	Agent    string   `json:"agent"`
	Label    string   `json:"label"`
	Roles    []string `json:"roles"`
}

// RouteInput adds a route to a gateway profile or replaces what one says.
// It is the whole route as the form shows it: the address the profile's
// key is sent to, what is declared behind it, the model of every role.
type RouteInput struct {
	Alias        string        `json:"alias"`
	Protocol     string        `json:"protocol"`
	BaseURL      string        `json:"baseUrl"`
	Upstream     string        `json:"upstream"`
	Models       []ModelChoice `json:"models"`
	DisableBetas bool          `json:"disableBetas"`
}

// ProfileCheckRow is one finding of a profile's checks. Status is PASS,
// WARN or FAIL.
type ProfileCheckRow struct {
	Check  string `json:"check"`
	Status string `json:"status"`
	Detail string `json:"detail" redact:"secrets"`
}

// ProfileChanged is the outcome of a change of a profile: the profile as
// it is now, and what the change did besides (agents that still run as
// before, sandboxes whose staged git credential was rewritten).
type ProfileChanged struct {
	Profile ProfileView `json:"profile"`
	Notes   []string    `json:"notes" redact:"secrets"`
}

// ForgeRenewInput replaces the forge credential of a git-forge profile.
// Secret is the new one, as the forge showed it; Days the lifetime it was
// created with.
type ForgeRenewInput struct {
	Alias  string `json:"alias"`
	Days   int    `json:"days"`
	Secret string `json:"secret"`
}

// ModelChoice maps one role of an agent to a model of a gateway.
type ModelChoice struct {
	Role  string `json:"role"`
	Model string `json:"model"`
}

// ProfileKind is a kind of profile the window can register, with the roles
// its model map has to fill; none for a kind without a gateway.
type ProfileKind struct {
	Kind  string   `json:"kind"`
	Label string   `json:"label"`
	Roles []string `json:"roles"`
}

// NewProfileInput is a profile to register. Secret is the credential; it
// goes to the daemon and is not kept by this application.
type NewProfileInput struct {
	Alias        string        `json:"alias"`
	Kind         string        `json:"kind"`
	AccountLabel string        `json:"accountLabel"`
	BaseURL      string        `json:"baseUrl"`
	Models       []ModelChoice `json:"models"`
	Secret       string        `json:"secret"`
	SetDefault   bool          `json:"setDefault"`
	// Upstream is what is behind an Anthropic gateway when its
	// administrator says so ("aws-bedrock"), empty otherwise. DisableBetas
	// makes Claude Code send none of its experimental beta fields through
	// the route, which Bedrock needs.
	Upstream     string `json:"upstream"`
	DisableBetas bool   `json:"disableBetas"`
}

// SetupView is a published agent setup on the Agent setup screen.
type SetupView struct {
	Name      string    `json:"name"`
	Mode      string    `json:"mode"`
	Owner     string    `json:"owner"`
	Origin    string    `json:"origin"`
	Revision  string    `json:"revision"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	Revisions int       `json:"revisions"`
	Sandboxes int       `json:"sandboxes"`
	Default   bool      `json:"default"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SetupSecretRow is one secret a setup names: whether it has a value,
// never the value.
type SetupSecretRow struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// SetupSecretInput stores the value of a setup's secret. Value goes to the
// daemon and is not kept by this application.
type SetupSecretInput struct {
	Setup string `json:"setup"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// AccessKeyRow is a device key on the Access screen. Scope is one of
// ScopeAll (every sandbox), ScopeSandboxes (the ones in Sandboxes),
// ScopeOperator (the control channel of a remote, no sandbox) and
// ScopeUnknown.
type AccessKeyRow struct {
	Device      string    `json:"device"`
	KeyType     string    `json:"keyType"`
	Fingerprint string    `json:"fingerprint"`
	Scope       string    `json:"scope"`
	Sandboxes   []string  `json:"sandboxes"`
	Revoked     bool      `json:"revoked"`
	CreatedAt   time.Time `json:"createdAt"`
}

// AccessKeyInput registers a device's public key.
type AccessKeyInput struct {
	Device string `json:"device"`
	// PublicKey is the one line of the device's .pub file.
	PublicKey string `json:"publicKey"`
	// AllSandboxes grants every sandbox, present and future; otherwise
	// Sandboxes names the ones the key reaches.
	AllSandboxes bool     `json:"allSandboxes"`
	Sandboxes    []string `json:"sandboxes"`
	// RemoteControl makes the key an operator key: it opens no sandbox
	// and runs smith commands on this workstation from a remote device,
	// with the rights of the operator. It goes with neither of the two
	// fields above.
	RemoteControl bool `json:"remoteControl"`
}

// AccessKeyAdded is the outcome of registering a key: Added is false when
// the person declined the confirmation.
type AccessKeyAdded struct {
	Added bool         `json:"added"`
	Key   AccessKeyRow `json:"key"`
}

// AccessKeyRevoked is the outcome of a revoke: Revoked is false when the
// person declined. Disconnected counts the sandboxes whose open connections
// the daemon closed (it ends them per sandbox and does not count them), and
// Sandboxes names them; Note is what the daemon says about the revoke.
type AccessKeyRevoked struct {
	Revoked      bool     `json:"revoked"`
	Disconnected int      `json:"disconnected"`
	Sandboxes    []string `json:"sandboxes"`
	Note         string   `json:"note" redact:"secrets"`
}

// RemoteRow is a workstation registered on this device.
type RemoteRow struct {
	Name             string `json:"name"`
	GatewayHost      string `json:"gatewayHost"`
	GatewayPort      int    `json:"gatewayPort"`
	OperatorUser     string `json:"operatorUser"`
	OperatorIdentity string `json:"operatorIdentity"`
	KnownHostsFile   string `json:"knownHostsFile"`
	// Pinned is true once a sync recorded which workstation answers under
	// this name.
	Pinned bool `json:"pinned"`
	// Current is true for the remote this device runs against.
	Current bool `json:"current"`
}

// RemotesView is the Remotes screen: the registry of this device and which
// daemon is in effect, and why.
type RemotesView struct {
	Remotes []RemoteRow `json:"remotes"`
	// InEffect is the remote this application talks to now, empty for the
	// daemon of this host; Source says where the choice came from
	// (SMITH_REMOTE or remotes.yaml).
	InEffect string `json:"inEffect"`
	Source   string `json:"source"`
	// Forced is true when SMITH_REMOTE is set in the environment of this
	// application: it wins over the choice made here.
	Forced bool `json:"forced"`
	// Path is the registry file.
	Path string `json:"path"`
}

// RemoteInput registers a workstation. Only the name and the gateway are
// required; the account on the workstation and the known_hosts file are
// the registry's defaults (see Remotes.Add).
type RemoteInput struct {
	Name             string `json:"name"`
	GatewayHost      string `json:"gatewayHost"`
	GatewayPort      int    `json:"gatewayPort"`
	OperatorIdentity string `json:"operatorIdentity"`
}

// RemoteSyncResult is what a sync of a remote wrote.
type RemoteSyncResult struct {
	Name       string   `json:"name"`
	ConfigFile string   `json:"configFile"`
	KnownHosts string   `json:"knownHosts"`
	Aliases    []string `json:"aliases"`
	// Pinned is true when this sync recorded the workstation's identity.
	Pinned bool     `json:"pinned"`
	Notes  []string `json:"notes" redact:"secrets"`
}
