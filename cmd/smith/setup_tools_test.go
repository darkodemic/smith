package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/darkodemic/smith/internal/client"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// toolsDaemon is a control server that answers the two calls the install
// makes for the VM tools generation, and records the refreshes it was
// asked for.
type toolsDaemon struct {
	status    controlapi.ImageRefreshStatus
	result    controlapi.ImageRefreshResult
	err       error
	refreshes []controlapi.ImageRefreshParams
}

func (d *toolsDaemon) client(t *testing.T) *client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.sock")
	srv := control.NewServer(&control.GroupAuthorizer{ExtraOperatorUIDs: []uint32{uint32(os.Getuid())}}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	srv.Handle(controlapi.MethodImageRefreshStatus, func(context.Context, *control.Call) (any, error) {
		return d.status, nil
	})
	srv.Handle(controlapi.MethodImageRefresh, func(_ context.Context, call *control.Call) (any, error) {
		var p controlapi.ImageRefreshParams
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		d.refreshes = append(d.refreshes, p)
		if d.err != nil {
			return nil, d.err
		}
		_ = call.Progress(control.Progress{Stage: "image refresh", Message: "placing the tools generation"})
		return d.result, nil
	})
	ln, err := control.ListenUnix(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, ln) }()
	return &client{Session: core.NewSession(func(ctx context.Context) (*control.Client, func() error, error) {
		c, err := control.Dial(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	})}
}

// TestInstallBuildsTheFirstToolsGeneration covers ADR-0037 D7 (addendum of
// 26 November 2026): an install with the VM backend builds the tools
// generation when smithd has none,
// with a refresh that leaves the container image alone, and leaves an
// existing generation to the refresh.
func TestInstallBuildsTheFirstToolsGeneration(t *testing.T) {
	ctx := context.Background()
	versions := map[string]string{"claude-code": "2.1.326", "codex-cli": "0.172.0"}
	missing := controlapi.ImageRefreshStatus{ToolsError: "no tools generation under /var/lib/smith/tools"}
	built := controlapi.ImageRefreshResult{Tools: &controlapi.ToolsGenerationResult{Generation: "20261126T154145Z", Built: true, Components: versions}}
	cases := []struct {
		name      string
		daemon    toolsDaemon
		refreshes int
		pending   bool
		want      []string
	}{
		{
			name:   "a generation exists",
			daemon: toolsDaemon{status: controlapi.ImageRefreshStatus{Tools: &controlapi.ToolsGenerationStatus{Generation: "20261101T020000Z", CreatedAt: time.Now(), Components: versions}}},
			want:   []string{"· VM tools generation 20261101T020000Z is in place (claude-code 2.1.326, codex-cli 0.172.0); nothing to build"},
		},
		{
			name:      "none yet",
			daemon:    toolsDaemon{status: missing, result: built},
			refreshes: 1,
			want: []string{"· the VM backend has no tools generation yet",
				"✓ VM tools generation 20261126T154145Z is current (claude-code 2.1.326, codex-cli 0.172.0)"},
		},
		{
			name:      "the generation cannot be placed",
			daemon:    toolsDaemon{status: missing, result: controlapi.ImageRefreshResult{Tools: &controlapi.ToolsGenerationResult{Error: "executables not at hand: herdr 0.9.5"}}},
			refreshes: 1,
			pending:   true,
			want:      []string{"✗ building the first VM tools generation\n", "! the tools generation was not built: executables not at hand: herdr 0.9.5"},
		},
		{
			name:      "the refresh fails",
			daemon:    toolsDaemon{status: missing, err: ops.New(ops.CategoryPrecondition, "the image refresh goes through smith-egress")},
			refreshes: 1,
			pending:   true,
			want:      []string{"! the tools generation was not built: the image refresh goes through smith-egress"},
		},
		{
			name:    "smithd runs without the VM backend",
			daemon:  toolsDaemon{},
			pending: true,
			want:    []string{"! smithd runs without the VM backend", "sudo systemctl restart smithd.service"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := c.daemon
			var out bytes.Buffer
			a := newApp(&out, &out)
			pending := a.firstToolsGeneration(ctx, d.client(t))
			if len(d.refreshes) != c.refreshes {
				t.Fatalf("refreshes = %+v, want %d\n%s", d.refreshes, c.refreshes, out.String())
			}
			for _, p := range d.refreshes {
				if !p.ToolsOnly || p.Check {
					t.Fatalf("the install must ask for the tools generation only, got %+v", p)
				}
			}
			if c.pending != (len(pending) == 1 && pending[0].Command == "smith image refresh") {
				t.Fatalf("pending = %+v", pending)
			}
			for _, want := range c.want {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output is missing %q:\n%s", want, out.String())
				}
			}
		})
	}
}
