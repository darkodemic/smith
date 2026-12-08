package sessioninit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/authenv"
	"github.com/darkodemic/smith/internal/vmseed"
)

// Launch staging (ADR-0010). The supervisor, running as container root,
// stages one agent launch as a JSON file under LaunchStageDir/<id>/ that the
// sandbox user can read but not write. The pane wrapper `agent launch --id`
// runs as the sandbox user, reads the file, composes environment and argv
// and execs the agent. Herdr and the pane's shell only ever see the launch
// ID, never environment values; the same path later carries the selected
// credential for the pre-v1 auth work without any change to the terminal
// integration.

// DefaultLaunchStageDir is the tmpfs-backed root of staged launches in the
// image.
const DefaultLaunchStageDir = "/run/smith-agent-launch"

// LaunchStageDir is the stage root in use. Tests point it at a temporary
// directory; staging into the default root is a root-only operation.
var LaunchStageDir = DefaultLaunchStageDir

// LaunchFile is the staged document name.
const LaunchFile = "launch.json"

// MaxLaunchBytes bounds the launch document a caller hands to Stage.
const MaxLaunchBytes = 64 << 10

// maxProxyEnvBytes bounds what Stage adds to the document: the sandbox's
// proxy variables (stageProxyEnv).
const maxProxyEnvBytes = 4 << 10

// maxStagedLaunchBytes bounds the document as it is staged and read back.
const maxStagedLaunchBytes = MaxLaunchBytes + maxProxyEnvBytes

var launchIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)

// LaunchRequest is the staged launch document.
type LaunchRequest struct {
	Argv []string          `json:"argv"`
	Cwd  string            `json:"cwd,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
	// OOMScoreAdj is applied by the wrapper before exec; 0 leaves it alone.
	OOMScoreAdj int `json:"oom_score_adj,omitempty"`
	// Files are staged next to the launch document as root-owned,
	// group-readable regular files (for example a settings snapshot). They
	// survive Unstage so a running agent can keep reading them.
	Files map[string]string `json:"files,omitempty"`
}

// MaxStagedFileBytes bounds each staged file.
const MaxStagedFileBytes = 256 << 10

var stagedFileRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Validate checks the request without touching the filesystem.
func (r *LaunchRequest) Validate() error {
	if len(r.Argv) == 0 || !filepath.IsAbs(r.Argv[0]) {
		return errors.New("launch argv must start with an absolute executable path")
	}
	for _, a := range r.Argv {
		if strings.ContainsRune(a, 0) {
			return errors.New("launch argv contains a NUL byte")
		}
	}
	if r.Cwd != "" && !filepath.IsAbs(r.Cwd) {
		return errors.New("launch cwd must be absolute")
	}
	for k, v := range r.Env {
		if !envKeyRE.MatchString(k) || strings.ContainsAny(v, "\x00\n") {
			return fmt.Errorf("launch env entry %q is not valid", k)
		}
	}
	if r.OOMScoreAdj < 0 || r.OOMScoreAdj > 1000 {
		return errors.New("oom_score_adj must be within 0..1000")
	}
	for name, content := range r.Files {
		if !stagedFileRE.MatchString(name) || name == LaunchFile || strings.HasPrefix(name, ".") {
			return fmt.Errorf("staged file name %q is not valid", name)
		}
		if len(content) > MaxStagedFileBytes {
			return fmt.Errorf("staged file %s exceeds %d bytes", name, MaxStagedFileBytes)
		}
	}
	return nil
}

// stagedFile returns the in-runtime path of a staged file.
func StagedFilePath(id, name string) string { return filepath.Join(launchDir(id), name) }

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidLaunchID reports whether id is a safe staging identifier.
func ValidLaunchID(id string) bool { return launchIDRE.MatchString(id) }

func launchDir(id string) string { return filepath.Join(LaunchStageDir, id) }

// Stage writes the launch document for id. It runs as root: the directory
// is owned by root with the sandbox group, so the wrapper can read and
// nobody in the sandbox can replace the document. An existing stage with
// the same id is replaced.
func Stage(id string, gid int, r io.Reader) error {
	if !ValidLaunchID(id) {
		return errors.New("launch id must match " + launchIDRE.String())
	}
	if os.Geteuid() != 0 && LaunchStageDir == DefaultLaunchStageDir {
		return errors.New("staging a launch requires root: the stage root must stay owned by root")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxLaunchBytes+1))
	if err != nil {
		return fmt.Errorf("read launch document: %w", err)
	}
	if len(data) > MaxLaunchBytes {
		return fmt.Errorf("launch document exceeds %d bytes", MaxLaunchBytes)
	}
	var req LaunchRequest
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("launch document does not parse: %w", err)
	}
	if dec.More() {
		return errors.New("launch document has trailing data")
	}
	if err := req.Validate(); err != nil {
		return err
	}
	environ, err := runtimeEnviron()
	if err != nil {
		return err
	}
	if err := stageProxyEnv(&req, environ); err != nil {
		return err
	}
	if err := refuseSymlink(LaunchStageDir); err != nil {
		return err
	}
	if err := os.MkdirAll(LaunchStageDir, 0o755); err != nil {
		return fmt.Errorf("create stage root: %w", err)
	}
	if err := refuseSymlink(LaunchStageDir); err != nil {
		return err
	}
	dir := launchDir(id)
	_ = os.RemoveAll(dir)
	if err := os.Mkdir(dir, 0o750); err != nil {
		return fmt.Errorf("create stage dir: %w", err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 0, gid); err != nil {
			return fmt.Errorf("chown stage dir: %w", err)
		}
	}
	for name, content := range req.Files {
		if err := writeStaged(filepath.Join(dir, name), []byte(content), gid); err != nil {
			return err
		}
	}
	canonical, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if len(canonical) > maxStagedLaunchBytes {
		// ReadLaunch would refuse it; saying so here names the cause.
		return fmt.Errorf("launch document is %d bytes with the sandbox's proxy variables, above the limit of %d", len(canonical), maxStagedLaunchBytes)
	}
	tmp := filepath.Join(dir, ".launch.json.tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return fmt.Errorf("write launch document: %w", err)
	}
	if _, err := f.Write(canonical); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(tmp, 0, gid); err != nil {
			return fmt.Errorf("chown launch document: %w", err)
		}
	}
	return os.Rename(tmp, filepath.Join(dir, LaunchFile))
}

// seedDir is where a VM guest mounts the seed share with its session
// document, and seedMounted reports whether it is mounted; tests replace
// both.
var (
	seedDir     = vmseed.GuestMount
	seedMounted = func() bool { return isMountPoint("/proc/self/mountinfo", vmseed.GuestMount) }
)

// isMountPoint reports whether dir is a mount point in the mount table at
// path (the format of /proc/self/mountinfo, whose fifth field is the mount
// point).
func isMountPoint(path, dir string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) > 4 && fields[4] == dir {
			return true
		}
	}
	return false
}

// runtimeEnviron is the environment the backend gave the runtime, as the
// root stage step can know it. In a container that is the step's own
// environment: smithd starts it through the backend, not from a shell of
// the sandbox user. In a VM guest the step runs in a root ssh login of the
// control channel, whose environment is not the session's, so it is the
// session document on the seed share. The share counts only as a mount:
// a directory of that name is something the sandbox user of a container
// could make, a mount in the stage step's mount namespace is not.
func runtimeEnviron() ([]string, error) {
	if !seedMounted() {
		return os.Environ(), nil
	}
	session, err := vmseed.Load(seedDir)
	if err != nil {
		return nil, fmt.Errorf("read the session document for the proxy variables: %w", err)
	}
	out := make([]string, 0, len(session.Env))
	for k, v := range session.Env {
		out = append(out, k+"="+v)
	}
	return out, nil
}

// stageProxyEnv writes the sandbox's proxy variables into the launch, for
// the keys the request does not set itself. They are the one part of the
// environment inventory that a sandbox gets outside the launch document:
// the backend sets them on the runtime (ADR-0009), and Stage, started by
// smithd as root and not from a shell of the sandbox user, knows them as
// the backend set them (runtimeEnviron). The wrapper takes them from the
// document and drops what it inherited (LaunchEnviron), so a proxy named
// in a shell rc file does not reach the agent. A sandbox without egress
// has none, and its agent then gets none.
func stageProxyEnv(req *LaunchRequest, environ []string) error {
	proxy := proxyEnviron(environ)
	size := 0
	for _, kv := range proxy {
		size += len(kv)
	}
	if size > maxProxyEnvBytes/2 {
		return fmt.Errorf("the sandbox's proxy variables take %d bytes, more than a launch document carries", size)
	}
	for _, kv := range proxy {
		k, v, _ := strings.Cut(kv, "=")
		if _, set := req.Env[k]; set {
			continue
		}
		if req.Env == nil {
			req.Env = map[string]string{}
		}
		req.Env[k] = v
	}
	return nil
}

// Unstage removes the launch document (the only carrier of secrets); other
// staged files stay for the running agent and the directory disappears
// once nothing else is in it. A missing stage is not an error.
func Unstage(id string) error {
	if !ValidLaunchID(id) {
		return errors.New("launch id must match " + launchIDRE.String())
	}
	dir := launchDir(id)
	if err := refuseSymlink(dir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, LaunchFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(entries) == 0 {
		return os.Remove(dir)
	}
	return nil
}

// writeStaged writes one root-owned, group-readable regular file.
func writeStaged(p string, content []byte, gid int) error {
	if err := refuseSymlink(p); err != nil {
		return err
	}
	_ = os.Remove(p)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return fmt.Errorf("write staged file: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(p, 0, gid); err != nil {
			return fmt.Errorf("chown staged file: %w", err)
		}
	}
	return nil
}

// ReadLaunch loads and validates a staged launch as the sandbox user.
func ReadLaunch(id string) (*LaunchRequest, error) {
	if !ValidLaunchID(id) {
		return nil, errors.New("launch id must match " + launchIDRE.String())
	}
	p := filepath.Join(launchDir(id), LaunchFile)
	fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open staged launch %s: %w", id, err)
	}
	f := os.NewFile(uintptr(fd), p)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStagedLaunchBytes {
		return nil, errors.New("staged launch is not a regular bounded file")
	}
	var req LaunchRequest
	dec := json.NewDecoder(io.LimitReader(f, maxStagedLaunchBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("staged launch does not parse: %w", err)
	}
	if err := req.Validate(); err != nil {
		return nil, err
	}
	return &req, nil
}

// LaunchEnviron composes the process environment for a staged launch: the
// wrapper's inherited environment (the pane shell's workload environment)
// with the staged entries applied on top.
//
// The inherited environment is not trusted for the variables of the
// environment inventory (authenv): the pane shell reads its rc file from a
// home the sandbox user can write, so anything running in the sandbox could
// otherwise name another credential, provider, base URL, proxy or CA for
// the next launch and override the route the operator chose (issue #55).
// Those variables reach the agent from the staged launch only; everything
// else the wrapper inherited passes.
func LaunchEnviron(inherited []string, staged map[string]string) []string {
	merged := map[string]string{}
	order := []string{}
	for _, kv := range inherited {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || authenv.Managed(k) {
			continue
		}
		if _, seen := merged[k]; !seen {
			order = append(order, k)
		}
		merged[k] = v
	}
	keys := make([]string, 0, len(staged))
	for k := range staged {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		if _, seen := merged[k]; !seen {
			order = append(order, k)
		}
		merged[k] = staged[k]
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+merged[k])
	}
	return out
}

// Launch is the pane wrapper: it reads the staged launch, applies the OOM
// preference and execs the agent. It never returns on success. With dryRun
// it prints the resolved argv, cwd and environment keys as JSON instead.
func Launch(id string, dryRun bool, stdout io.Writer) error {
	req, err := ReadLaunch(id)
	if err != nil {
		return err
	}
	env := LaunchEnviron(os.Environ(), req.Env)
	if dryRun {
		keys := make([]string, 0, len(env))
		for _, kv := range env {
			k, _, _ := strings.Cut(kv, "=")
			keys = append(keys, k)
		}
		return json.NewEncoder(stdout).Encode(map[string]any{"argv": req.Argv, "cwd": req.Cwd, "env_keys": keys, "oom_score_adj": req.OOMScoreAdj})
	}
	if req.Cwd != "" {
		if err := os.Chdir(req.Cwd); err != nil {
			return fmt.Errorf("chdir %s: %w", req.Cwd, err)
		}
	}
	if req.OOMScoreAdj > 0 {
		if err := os.WriteFile("/proc/self/oom_score_adj", []byte(strconv.Itoa(req.OOMScoreAdj)), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "smith-session-init agent launch: cannot set oom_score_adj: %v\n", err)
		}
	}
	return syscall.Exec(req.Argv[0], req.Argv, env)
}

// refuseSymlink rejects a path that exists as a symbolic link.
func refuseSymlink(p string) error {
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link; refusing", p)
	}
	return nil
}
