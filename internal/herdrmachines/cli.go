package herdrmachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/quietrun"
)

// Time limits of one herdr call. Adding a machine connects to the sandbox
// over SSH and checks its server; the other calls only change the local
// catalog.
const (
	addTimeout  = time.Minute
	callTimeout = 15 * time.Second
)

// CLI drives `herdr machine`. Every call runs through quietrun, so neither
// Herdr nor the ssh it starts can ask a question; and a machine is always
// added with the session named explicitly (ADR-0028 D6).
type CLI struct {
	// Path is the herdr executable.
	Path string
	// Run replaces process execution in tests; nil runs Path. It returns
	// the standard output, and an error that carries what Herdr printed.
	Run func(ctx context.Context, argv []string) ([]byte, error)
}

// List returns the saved machines. It fails on a Herdr without saved
// machines (before 0.9) as well as on output it cannot read.
func (c CLI) List(ctx context.Context) ([]Profile, error) {
	out, err := c.run(ctx, callTimeout, "machine", "list", "--json")
	if err != nil {
		return nil, err
	}
	var list []Profile
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("herdr machine list --json printed something unexpected: %w", err)
	}
	return list, nil
}

// Apply carries out one action of a plan.
func (c CLI) Apply(ctx context.Context, a Action) error {
	switch a.Kind {
	case Add:
		_, err := c.run(ctx, addTimeout, "machine", "add", a.Target, "--label", a.Label, "--remote-session", Session)
		return err
	case Enable, Disable, Remove:
		if a.ID == "" {
			return fmt.Errorf("herdr machine %s needs a profile id", a.Kind)
		}
		_, err := c.run(ctx, callTimeout, "machine", string(a.Kind), a.ID)
		return err
	}
	return fmt.Errorf("unknown herdr machine action %q", a.Kind)
}

// run bounds the call by timeout, or by an earlier deadline of ctx, and
// says how long it ran when either ends it.
func (c CLI) run(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := append([]string{c.Path}, args...)
	if c.Run != nil {
		return c.Run(ctx, argv)
	}
	stdout, stderr, err := quietrun.Run(ctx, argv)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("herdr %s did not finish within %s", strings.Join(args[:2], " "), time.Since(start).Round(time.Second))
		}
		if msg := lastLine(string(stderr), string(stdout)); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("herdr %s: %w", strings.Join(args[:2], " "), err)
	}
	return stdout, nil
}

// lastLine is the last non-empty line of the first stream that has one;
// Herdr ends a failure with the line that says what went wrong.
func lastLine(streams ...string) string {
	for _, s := range streams {
		lines := strings.Split(strings.TrimSpace(s), "\n")
		if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
			return l
		}
	}
	return ""
}
