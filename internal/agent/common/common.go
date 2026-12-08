// Package common holds helpers shared by the real agent adapters: version
// probing, file existence checks through the runtime executor and the
// controlled stop command. Everything runs as the sandbox user through argv
// only; there is no shell anywhere.
package common

import (
	"context"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// VersionRE extracts the first dotted version number from a --version line.
var VersionRE = regexp.MustCompile(`\b(\d+\.\d+\.\d+)\b`)

// ProbeVersion runs "<binary> --version" as the sandbox user and returns the
// parsed version. A missing binary is precondition_failed with remediation.
func ProbeVersion(ctx context.Context, exec backend.Executor, binary, user string) (string, error) {
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{binary, "--version"}, User: user})
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot run "+binary+" --version")
	}
	if res.ExitCode != 0 {
		return "", ops.Newf(ops.CategoryPrecondition, "%s --version exited with %d", binary, res.ExitCode).
			WithRemediation("the runtime image must contain the pinned agent binary at " + binary)
	}
	out := strings.TrimSpace(string(res.Stdout))
	if out == "" {
		out = strings.TrimSpace(string(res.Stderr))
	}
	m := VersionRE.FindStringSubmatch(out)
	if m == nil {
		return "", ops.New(ops.CategoryPrecondition, "cannot parse version from "+binary+": "+out)
	}
	return m[1], nil
}

// FileExists reports whether a regular, non-empty file exists at p inside the
// runtime, checked as the sandbox user so permissions are honoured.
func FileExists(ctx context.Context, exec backend.Executor, user, p string) (bool, error) {
	if !path.IsAbs(p) {
		return false, ops.New(ops.CategoryInvalidInput, "state path must be absolute: "+p)
	}
	res, err := exec.Exec(ctx, backend.Command{Argv: []string{"/usr/bin/test", "-s", p}, User: user})
	if err != nil {
		return false, ops.Wrap(ops.CategoryBackend, err, "cannot check "+p)
	}
	return res.ExitCode == 0, nil
}

// Glob lists files matching a name pattern under dir inside the runtime,
// newest first by modification time. It relies on find(1) from findutils,
// which the runtime image installs.
func Glob(ctx context.Context, exec backend.Executor, user, dir, namePattern string) ([]string, error) {
	res, err := exec.Exec(ctx, backend.Command{
		Argv: []string{"/usr/bin/find", dir, "-type", "f", "-name", namePattern, "-printf", "%T@ %p\n"},
		User: user,
	})
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "cannot list "+dir)
	}
	if res.ExitCode != 0 {
		return nil, nil
	}
	type entry struct {
		mtime float64
		path  string
	}
	var entries []entry
	for _, line := range strings.Split(strings.TrimSpace(string(res.Stdout)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) != 2 {
			continue
		}
		mt, err := strconv.ParseFloat(parts[0], 64)
		if err != nil {
			continue
		}
		entries = append(entries, entry{mt, parts[1]})
	}
	// Insertion sort, newest first; lists are tiny.
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j-1].mtime < entries[j].mtime; j-- {
			entries[j-1], entries[j] = entries[j], entries[j-1]
		}
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.path
	}
	return out, nil
}

// StopCommand builds the controlled stop: SIGTERM to a known PID when the
// caller has one (from the terminal provider or supervisor), otherwise
// pkill on the exact binary path for processes of the sandbox user.
func StopCommand(user string, pid int, binary string) backend.Command {
	if pid > 0 {
		return backend.Command{Argv: []string{"/bin/kill", "-TERM", strconv.Itoa(pid)}, User: user}
	}
	return backend.Command{Argv: []string{"/usr/bin/pkill", "-TERM", "-u", user, "-f", "^" + regexp.QuoteMeta(binary) + `( |$)`}, User: user}
}

// PIDFromOptions reads an optional "pid" launch option.
func PIDFromOptions(opts map[string]string) int {
	if opts == nil {
		return 0
	}
	n, err := strconv.Atoi(opts["pid"])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// EnvSlice converts an environment map into KEY=VALUE pairs in stable order.
func EnvSlice(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}
