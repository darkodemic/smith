// Command smith-authorized-keys is the OpenSSH AuthorizedKeysCommand for the
// gateway and operator accounts. sshd runs it as the unprivileged
// smith-access user with "%u %t %k"; it reads the manifest that smithd
// publishes, applies the root-owned policy and prints authorized_keys lines
// whose options it generates itself: permitopen-pinned forwarding lines for
// the gateway account, fully restricted lines for the operator account and
// only for keys with the remote-control scope. Without grants it prints
// nothing; on any policy or parse problem it exits non-zero so that
// authentication fails closed. An optional leading `--policy PATH` (set in
// the root-owned sshd_config, used by tests) overrides the policy location.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/darkodemic/smith/internal/access"
)

// DefaultPolicyPath is the root-owned policy location.
const DefaultPolicyPath = "/etc/smith/access-policy.json"

func main() {
	os.Exit(run(os.Args[1:], os.Getenv("SMITH_ACCESS_POLICY"), os.Stdout, os.Stderr))
}

func run(args []string, policyPath string, stdout, stderr io.Writer) int {
	if len(args) == 5 && args[0] == "--policy" {
		policyPath = args[1]
		args = args[2:]
	}
	if len(args) != 3 {
		fmt.Fprintln(stderr, "usage: smith-authorized-keys [--policy PATH] USER KEYTYPE KEYBASE64")
		return 1
	}
	if policyPath == "" {
		policyPath = DefaultPolicyPath
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lines, err := authorize(ctx, policyPath, args[0], args[1], args[2])
	if err != nil {
		fmt.Fprintf(stderr, "smith-authorized-keys: %v\n", err)
		return 1
	}
	for _, l := range lines {
		fmt.Fprintln(stdout, l)
	}
	return 0
}

func loadPolicy(path string) (access.Policy, error) {
	data, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G703: the path is built from validated components, not taken from the request as given
	if err != nil {
		return access.Policy{}, fmt.Errorf("policy unreadable: %w", err)
	}
	var p access.Policy
	if err := json.Unmarshal(data, &p); err != nil {
		return access.Policy{}, fmt.Errorf("policy does not parse: %w", err)
	}
	if p.MaxBytes == 0 {
		p.MaxBytes = access.DefaultMaxManifestBytes
	}
	if err := p.Validate(); err != nil {
		return access.Policy{}, err
	}
	return p, nil
}

func authorize(ctx context.Context, policyPath, user, keyType, keyBase64 string) ([]string, error) {
	type result struct {
		lines []string
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		p, err := loadPolicy(policyPath)
		if err != nil {
			ch <- result{nil, err}
			return
		}
		operator := p.OperatorAccount != "" && user == p.OperatorAccount
		if user != p.GatewayAccount && !operator {
			// Not our account: no keys, but not an error either.
			ch <- result{nil, nil}
			return
		}
		m, err := access.ReadManifest(p.ManifestPath, p.MaxBytes)
		if err != nil {
			ch <- result{nil, err}
			return
		}
		var lines []string
		if operator {
			lines, err = access.OperatorLines(m, p, keyType, keyBase64)
		} else {
			lines, err = access.GatewayLines(m, p, keyType, keyBase64)
		}
		ch <- result{lines, err}
	}()
	select {
	case r := <-ch:
		return r.lines, r.err
	case <-ctx.Done():
		return nil, fmt.Errorf("timed out reading access manifest")
	}
}
