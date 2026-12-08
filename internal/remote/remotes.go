// Package remote holds the client side of remote Smith use: the registry of
// known workstations, the exported ssh_config and known_hosts files the
// client renders from daemon-provided descriptors, and the SSH stdio
// transport that carries the control protocol through the smith-operator
// forced command. Nothing here trusts server-provided text as configuration:
// every value is validated before it is written into a file that ssh reads.
package remote

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
)

// SchemaVersion of the remotes registry file.
const SchemaVersion = 1

// DefaultOperatorUser is the host account behind the forced-command relay.
const DefaultOperatorUser = "smith-operator"

// DefaultRequestLiteral is the only command the relay account accepts.
const DefaultRequestLiteral = "smith-rpc"

// LocalName is the reserved remote name for the daemon of this host: as
// `--remote local`, `SMITH_REMOTE=local` or `smith remote use local` it
// overrides a current remote recorded on the device (ADR-0033 D2).
const LocalName = "local"

// ExitName is reserved for the subcommand that leaves the remote mode,
// `smith remote exit`, so that no remote can be registered under it.
const ExitName = "exit"

// Reserved reports whether name is one of the reserved remote names.
func Reserved(name string) bool { return name == LocalName || name == ExitName }

// Sources of the remote in effect (ADR-0033 D1), in order of precedence.
const (
	SourceFlag = "--remote"
	SourceEnv  = "SMITH_REMOTE"
	SourceFile = "remotes.yaml"
)

// Remote is one registered workstation.
type Remote struct {
	GatewayHost      string `yaml:"gateway_host"`
	GatewayPort      int    `yaml:"gateway_port,omitempty"`
	OperatorUser     string `yaml:"operator_user"`
	OperatorIdentity string `yaml:"operator_identity"`
	KnownHostsFile   string `yaml:"known_hosts_file"`
	HostUUID         string `yaml:"host_uuid,omitempty"`
}

// Registry is the on-disk remotes file.
type Registry struct {
	SchemaVersion int `yaml:"schema_version"`
	// Current is the remote `smith remote use` chose for this device
	// (ADR-0033 D3); empty means the local daemon. It applies after the
	// --remote flag and SMITH_REMOTE, see Resolve.
	Current string            `yaml:"current,omitempty"`
	Remotes map[string]Remote `yaml:"remotes"`
}

var (
	nameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	hostnameRE = regexp.MustCompile(`^(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(?:\.(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?))*\.?$|^\[?[0-9A-Fa-f:.]+\]?$`)
	pathRE     = regexp.MustCompile(`^[~/][A-Za-z0-9._/~-]*$`)
)

// ValidName reports whether s is an acceptable remote or alias component.
func ValidName(s string) bool { return nameRE.MatchString(s) }

// ValidHostname reports whether s is a hostname or IP literal safe for an
// ssh_config HostName directive.
func ValidHostname(s string) bool {
	return hostnameRE.MatchString(s) && !strings.ContainsAny(s, " \t\r\n#\"'")
}

// ValidPath reports whether p is a safe local file path for ssh_config.
func ValidPath(p string) bool { return pathRE.MatchString(p) }

// DefaultPath returns $XDG_CONFIG_HOME/smith/remotes.yaml.
func DefaultPath() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return filepath.Join("/etc", paths.DirName, "remotes.yaml")
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, paths.DirName, "remotes.yaml")
}

// Validate checks one remote entry.
func (r Remote) Validate() error {
	var problems []string
	if !ValidHostname(r.GatewayHost) {
		problems = append(problems, "gateway_host is not a valid hostname or address")
	}
	if r.GatewayPort < 0 || r.GatewayPort > 65535 {
		problems = append(problems, "gateway_port must be within 0..65535")
	}
	if !access.ValidUnixName(r.OperatorUser) {
		problems = append(problems, "operator_user is not a valid account name")
	}
	if !ValidPath(r.OperatorIdentity) {
		problems = append(problems, "operator_identity must be an absolute or ~ path")
	}
	if !ValidPath(r.KnownHostsFile) {
		problems = append(problems, "known_hosts_file must be an absolute or ~ path")
	}
	if r.HostUUID != "" && !access.ValidUUID(r.HostUUID) {
		problems = append(problems, "host_uuid is not a UUID")
	}
	if len(problems) > 0 {
		return ops.New(ops.CategoryInvalidInput, "remote entry is invalid: "+strings.Join(problems, "; "))
	}
	return nil
}

// Load reads the registry; a missing file is an empty registry.
func Load(path string) (*Registry, error) {
	reg := &Registry{SchemaVersion: SchemaVersion, Remotes: map[string]Remote{}}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return reg, nil
		}
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot read remotes file "+path)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(reg); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "remotes file does not parse: "+err.Error())
	}
	if reg.SchemaVersion != SchemaVersion {
		return nil, ops.Newf(ops.CategoryInvalidInput, "remotes file schema_version must be %d", SchemaVersion)
	}
	if reg.Remotes == nil {
		reg.Remotes = map[string]Remote{}
	}
	for name, r := range reg.Remotes {
		if !ValidName(name) {
			return nil, ops.New(ops.CategoryInvalidInput, "remotes file has an invalid remote name: "+name)
		}
		if Reserved(name) {
			return nil, ops.New(ops.CategoryInvalidInput, "remotes file registers the reserved name "+name).
				WithRemediation("remove that entry from " + path + "; `" + LocalName + "` means this host and `" + ExitName + "` is `smith remote exit`")
		}
		if err := r.Validate(); err != nil {
			return nil, ops.Coerce(err).WithRemediation("fix the entry for remote " + name + " in " + path)
		}
	}
	if reg.Current != "" && !ValidName(reg.Current) {
		return nil, ops.New(ops.CategoryInvalidInput, "remotes file has an invalid current remote: "+reg.Current).
			WithRemediation("run `smith remote exit`, or fix the current line in " + path)
	}
	return reg, nil
}

// Save writes the registry atomically with mode 0600.
func (reg *Registry) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return ops.Wrap(ops.CategoryBackend, err, "cannot create directory for "+path)
	}
	data, err := yaml.Marshal(reg)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "remotes encoding failed")
	}
	return access.WriteFileAtomic(path, data, 0o600)
}

// Add registers a new remote; an existing name is a conflict so that a
// typo cannot silently repoint an alias at another host.
func (reg *Registry) Add(name string, r Remote) error {
	if !ValidName(name) {
		return ops.New(ops.CategoryInvalidInput, "remote name must match "+nameRE.String())
	}
	if Reserved(name) {
		return ops.New(ops.CategoryInvalidInput, "remote name "+name+" is reserved").
			WithRemediation("`" + LocalName + "` means this host and `" + ExitName + "` is `smith remote exit`; pick another name")
	}
	if r.OperatorUser == "" {
		r.OperatorUser = DefaultOperatorUser
	}
	if err := r.Validate(); err != nil {
		return err
	}
	if _, exists := reg.Remotes[name]; exists {
		return ops.New(ops.CategoryConflict, "remote "+name+" already exists").
			WithRemediation("run `smith remote remove " + name + "` first if you want to change it")
	}
	reg.Remotes[name] = r
	return nil
}

// Remove forgets a remote. The managed ssh_config and known_hosts files a
// sync wrote are the caller's to clean up; they are shared by every remote.
// A remote that was the device's current one stops being it in the same
// change, so that the file never points at a remote it does not hold; the
// result says whether that happened.
func (reg *Registry) Remove(name string) (wasCurrent bool, err error) {
	if _, ok := reg.Remotes[name]; !ok {
		return false, ops.New(ops.CategoryNotFound, "remote "+name+" is not registered").
			WithRemediation("see `smith remote list`")
	}
	delete(reg.Remotes, name)
	if reg.Current == name {
		reg.Current = ""
		return true, nil
	}
	return false, nil
}

// Use records name as the device's current remote (ADR-0033 D3); LocalName
// clears it. The name must be registered, so that a typo cannot point every
// later command at nothing. It returns the previous choice, "" for local.
func (reg *Registry) Use(name string) (previous string, err error) {
	previous = reg.Current
	if name == LocalName {
		reg.Current = ""
		return previous, nil
	}
	if _, ok := reg.Remotes[name]; !ok {
		return previous, ops.New(ops.CategoryNotFound, "remote "+name+" is not registered").
			WithRemediation("see `smith remote list`, or register it with `smith remote add " + name + " --gateway HOST`")
	}
	reg.Current = name
	return previous, nil
}

// Resolve picks the remote a command runs against (ADR-0033 D1): the
// --remote flag, then SMITH_REMOTE, then the device's current remote in
// the registry, else the local daemon. It returns the remote's name, "" for
// the local daemon, and the source the choice came from ("" when no source
// chose and the local daemon applies). LocalName from any source means the
// local daemon. A typed flag is taken as it is and checked when the channel
// is opened, as before; a name from the shell or the file that no one
// registered is not_found here, so that a stale choice is seen before any
// connection is tried. load reads the registry and runs only when a source
// needs it.
func Resolve(flag, env string, load func() (*Registry, error)) (name, source string, err error) {
	reserved := func(n, src string) error {
		if n == LocalName || !Reserved(n) {
			return nil
		}
		return ops.New(ops.CategoryInvalidInput, n+" is not a remote name (from "+src+")").
			WithRemediation("`smith remote exit` leaves the remote mode; `" + LocalName + "` names this host")
	}
	if flag != "" {
		if err := reserved(flag, SourceFlag); err != nil {
			return "", "", err
		}
		if flag == LocalName {
			return "", SourceFlag, nil
		}
		return flag, SourceFlag, nil
	}
	if env != "" {
		if err := reserved(env, SourceEnv); err != nil {
			return "", "", err
		}
		if env == LocalName {
			return "", SourceEnv, nil
		}
		reg, err := load()
		if err != nil {
			return "", "", err
		}
		if _, ok := reg.Remotes[env]; !ok {
			return "", "", ops.New(ops.CategoryNotFound, "remote "+env+" is not registered (from "+SourceEnv+")").
				WithRemediation("see `smith remote list`; `smith remote add " + env + " --gateway HOST` registers it, `unset " + SourceEnv + "` drops the choice")
		}
		return env, SourceEnv, nil
	}
	reg, err := load()
	if err != nil {
		return "", "", err
	}
	if reg.Current == "" {
		return "", "", nil
	}
	if _, ok := reg.Remotes[reg.Current]; !ok {
		return "", "", ops.New(ops.CategoryNotFound, "the current remote "+reg.Current+" of this device is not registered").
			WithRemediation("run `smith remote use NAME` with a registered name, or `smith remote exit` to run against this host")
	}
	return reg.Current, SourceFile, nil
}

// Get returns a remote by name.
func (reg *Registry) Get(name string) (Remote, error) {
	r, ok := reg.Remotes[name]
	if !ok {
		return Remote{}, ops.New(ops.CategoryNotFound, "remote "+name+" is not registered").
			WithRemediation("run `smith remote add " + name + " --gateway HOST` first")
	}
	return r, nil
}

// Names lists remote names sorted.
func (reg *Registry) Names() []string {
	out := make([]string, 0, len(reg.Remotes))
	for n := range reg.Remotes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ExpandHome replaces a leading ~ with the user's home directory. Other
// values are returned unchanged; the caller validates them.
func ExpandHome(p string) (string, error) {
	if !strings.HasPrefix(p, "~") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", ops.Wrap(ops.CategoryPrecondition, err, "cannot resolve the home directory")
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}
