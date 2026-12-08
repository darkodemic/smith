package hcmachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/quietrun"
)

// Time limits of one hc call. Adding a machine connects to the sandbox over
// SSH; the other calls talk to the local core only, which hc starts when
// none runs.
const (
	addTimeout  = time.Minute
	callTimeout = 15 * time.Second
)

// CLI drives `hc machine` of the operator's herdr-core. Every call runs
// through quietrun, without a terminal: hc then never offers to copy itself
// to the other side, and Smith never passes --install, so an add cannot
// put a build into a sandbox (ADR-0038 D7). The calls run in hc's session
// of the environment, the one the operator's own hc and app use.
type CLI struct {
	// Path is the hc executable.
	Path string
	// Run replaces process execution in tests; nil runs Path. It returns
	// the standard output, and an *Error for a failure hc reported.
	Run func(ctx context.Context, argv []string) ([]byte, error)
}

// Error is a failure as hc reports it, a JSON object on standard error.
type Error struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Lasting reports whether trying the same call again would fail the same
// way until something changes: the core is already a machine here, the
// name is taken, or the other side has no hc this one can talk to.
func (e *Error) Lasting() bool {
	return e.Kind == "already_added" || e.Kind == "name_taken" || strings.HasPrefix(e.Kind, "hc_")
}

// List returns the machines of the local hc.
func (c CLI) List(ctx context.Context) ([]Machine, error) {
	out, err := c.run(ctx, callTimeout, "machine", "ls", "--json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Machines []Machine `json:"machines"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("hc machine ls --json printed something unexpected: %w", err)
	}
	return list.Machines, nil
}

// Add saves the sandbox at target as a machine called name and returns it
// as hc reports it, with the id of its core.
func (c CLI) Add(ctx context.Context, target, name string) (Machine, error) {
	out, err := c.run(ctx, addTimeout, "machine", "add", target, "--name", name, "--json")
	if err != nil {
		return Machine{}, err
	}
	var m Machine
	if err := json.Unmarshal(out, &m); err != nil || m.ID == "" {
		return Machine{}, fmt.Errorf("hc machine add --json printed something unexpected: %q", strings.TrimSpace(string(out)))
	}
	return m, nil
}

// Remove forgets the machine called name. Its terminals keep running in
// the sandbox.
func (c CLI) Remove(ctx context.Context, name string) error {
	_, err := c.run(ctx, callTimeout, "machine", "rm", name, "--json")
	return err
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
			return nil, fmt.Errorf("hc %s did not finish within %s", strings.Join(args[:2], " "), time.Since(start).Round(time.Second))
		}
		if e := ParseError(string(stderr)); e != nil {
			return nil, e
		}
		if msg := lastLine(string(stderr), string(stdout)); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, fmt.Errorf("hc %s: %w", strings.Join(args[:2], " "), err)
	}
	return stdout, nil
}

// ParseError finds hc's error object in what it wrote to standard error,
// where other lines may precede it; nil when there is none.
func ParseError(stderr string) *Error {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var doc struct {
			Error *Error `json:"error"`
		}
		if json.Unmarshal([]byte(line), &doc) == nil && doc.Error != nil && doc.Error.Message != "" {
			return doc.Error
		}
	}
	return nil
}

// lastLine is the last non-empty line of the first stream that has one.
func lastLine(streams ...string) string {
	for _, s := range streams {
		lines := strings.Split(strings.TrimSpace(s), "\n")
		if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
			return l
		}
	}
	return ""
}
