package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

type allowAll struct{ role Role }

func (a allowAll) Authorize(c Cred) (Principal, error) {
	return Principal{UID: c.UID, GID: c.GID, PID: c.PID, Role: a.role}, nil
}

type denyAll struct{}

func (denyAll) Authorize(Cred) (Principal, error) {
	return Principal{}, ops.New(ops.CategoryUnauthorized, "nope")
}

func startServer(t *testing.T, auth Authorizer) (*Server, *Client) {
	t.Helper()
	srv, client, _ := startServerPath(t, auth)
	return srv, client
}

func startServerPath(t *testing.T, auth Authorizer) (*Server, *Client, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "c.sock")
	srv := NewServer(auth, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	l, err := ListenUnix(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, l) }()
	client, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return srv, client, path
}

func TestPingRoundTrip(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("ping", func(ctx context.Context, call *Call) (any, error) {
		return map[string]any{"pong": true, "uid": call.Principal.UID}, nil
	})
	var out struct {
		Pong bool   `json:"pong"`
		UID  uint32 `json:"uid"`
	}
	if err := client.Call(context.Background(), "ping", nil, &out, nil); err != nil {
		t.Fatal(err)
	}
	if !out.Pong || out.UID != uint32(os.Getuid()) {
		t.Fatalf("out = %+v", out)
	}
}

func TestUnknownMethodAndBadParams(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("echo", func(ctx context.Context, call *Call) (any, error) {
		var p struct {
			Name string `json:"name"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		return p, nil
	})
	err := client.Call(context.Background(), "missing", nil, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown method: %v", err)
	}
	err = client.Call(context.Background(), "echo", map[string]any{"name": "x", "bogus": 1}, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown param: %v", err)
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := client.Call(context.Background(), "echo", map[string]any{"name": "demo"}, &out, nil); err != nil || out.Name != "demo" {
		t.Fatalf("echo: %v %+v", err, out)
	}
}

func TestRoleEnforcement(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleRemoteOperator})
	srv.Handle("admin", func(ctx context.Context, call *Call) (any, error) { return "ok", nil })
	srv.Handle("shared", func(ctx context.Context, call *Call) (any, error) { return "ok", nil }, WithRoles(RoleOperator, RoleRemoteOperator))
	if err := client.Call(context.Background(), "admin", nil, nil, nil); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("admin should be unauthorized for remote operator: %v", err)
	}
	var s string
	if err := client.Call(context.Background(), "shared", nil, &s, nil); err != nil || s != "ok" {
		t.Fatalf("shared: %v %q", err, s)
	}
}

func TestRejectedPeerGetsErrorAndClose(t *testing.T) {
	_, client := startServer(t, denyAll{})
	err := client.Call(context.Background(), "ping", nil, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryUnauthorized && ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("expected unauthorized or closed channel, got %v", err)
	}
}

func TestProgressStreaming(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("slow", func(ctx context.Context, call *Call) (any, error) {
		for i := 1; i <= 3; i++ {
			if err := call.Progress(Progress{Stage: "step", Percent: i * 33, OperationID: "op-1"}); err != nil {
				return nil, err
			}
		}
		return "done", nil
	})
	var stages []int
	var out string
	err := client.Call(context.Background(), "slow", nil, &out, &CallOptions{OnProgress: func(p Progress) { stages = append(stages, p.Percent) }})
	if err != nil || out != "done" || len(stages) != 3 || stages[2] != 99 {
		t.Fatalf("err=%v out=%q stages=%v", err, out, stages)
	}
}

func TestHandlerPanicIsContained(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("boom", func(ctx context.Context, call *Call) (any, error) { panic("kaboom") })
	err := client.Call(context.Background(), "boom", nil, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryInternal {
		t.Fatalf("panic must surface as internal error, got %v", err)
	}
	var s string
	srv.Handle("ok", func(ctx context.Context, call *Call) (any, error) { return "still alive", nil })
	if err := client.Call(context.Background(), "ok", nil, &s, nil); err != nil {
		t.Fatalf("connection must survive a handler panic: %v", err)
	}
}

func TestProtocolMismatchAndOversizedLine(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("ping", func(ctx context.Context, call *Call) (any, error) { return nil, nil })
	// Raw write with a wrong protocol version.
	conn := client.conn.(net.Conn)
	if _, err := conn.Write([]byte(`{"id":"x","protocol":99,"method":"ping"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	line, err := readLine(client.reader)
	if err != nil || !strings.Contains(string(line), "unsupported") {
		t.Fatalf("mismatch response = %s err=%v", line, err)
	}
	big := strings.Repeat("a", MaxLineBytes+10)
	err = client.Call(context.Background(), "ping", map[string]string{"p": big}, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("oversized request must be rejected client-side, got %v", err)
	}
}

func TestConcurrentClients(t *testing.T) {
	srv, _, path := startServerPath(t, allowAll{RoleOperator})
	srv.Handle("id", func(ctx context.Context, call *Call) (any, error) {
		var p struct {
			N int `json:"n"`
		}
		if err := call.Params(&p); err != nil {
			return nil, err
		}
		time.Sleep(5 * time.Millisecond)
		return p.N, nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			c, err := Dial(context.Background(), path)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = c.Close() }()
			var got int
			if err := c.Call(context.Background(), "id", map[string]int{"n": n}, &got, nil); err != nil {
				errs <- err
				return
			}
			if got != n {
				errs <- errors.New("mismatched result")
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestGroupAuthorizer(t *testing.T) {
	a := &GroupAuthorizer{
		ControlGID:        4242,
		RemoteOperatorUID: 999,
		RemoteEnabled:     true,
		LookupGroups: func(uid uint32) ([]uint32, error) {
			if uid == 1000 {
				return []uint32{1000, 4242}, nil
			}
			return []uint32{uid}, nil
		},
	}
	if p, err := a.Authorize(Cred{UID: 999, GID: 999}); err != nil || p.Role != RoleRemoteOperator {
		t.Fatalf("remote: %+v %v", p, err)
	}
	if p, err := a.Authorize(Cred{UID: 1000, GID: 1000}); err != nil || p.Role != RoleOperator {
		t.Fatalf("group member: %+v %v", p, err)
	}
	if p, err := a.Authorize(Cred{UID: 1001, GID: 4242}); err != nil || p.Role != RoleOperator {
		t.Fatalf("primary gid: %+v %v", p, err)
	}
	if _, err := a.Authorize(Cred{UID: 1002, GID: 1002}); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("stranger: %v", err)
	}
	a.RemoteEnabled = false
	if _, err := a.Authorize(Cred{UID: 999, GID: 999}); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("disabled remote must be rejected: %v", err)
	}
}

func TestTransportFailuresCarryTheSentinel(t *testing.T) {
	// A server that closes the stream without answering.
	srv, client, _ := startServerPath(t, allowAll{RoleOperator})
	srv.Handle("hangup", func(ctx context.Context, call *Call) (any, error) {
		return nil, ops.New(ops.CategoryBackend, "daemon-side backend failure")
	})
	err := client.Call(context.Background(), "hangup", nil, nil, nil)
	if err == nil || errors.Is(err, ErrTransport) || ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("daemon error must not look like a transport failure: %v", err)
	}
	_ = client.Close()
	err = client.Call(context.Background(), "hangup", nil, nil, nil)
	if !errors.Is(err, ErrTransport) {
		t.Fatalf("closed stream must be a transport failure, got %v", err)
	}
}

func TestGroupAuthorizerIgnoresUnsetControlGroup(t *testing.T) {
	a := &GroupAuthorizer{LookupGroups: func(uint32) ([]uint32, error) { return []uint32{0}, nil }}
	if _, err := a.Authorize(Cred{UID: 5000, GID: 0, PID: 1}); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("gid 0 must not be treated as the control group when none is configured: %v", err)
	}
	a.ControlGID = 42
	if p, err := a.Authorize(Cred{UID: 5000, GID: 42, PID: 1}); err != nil || p.Role != RoleOperator {
		t.Fatalf("member of the control group must be operator: %+v %v", p, err)
	}
}

func TestSensitiveRoutesAreFlaggedOnTheCall(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	seen := map[string]bool{}
	srv.Handle("auth.import", func(_ context.Context, call *Call) (any, error) {
		seen["auth.import"] = call.Sensitive
		return map[string]any{}, nil
	}, Sensitive())
	srv.Handle("ping", func(_ context.Context, call *Call) (any, error) {
		seen["ping"] = call.Sensitive
		return map[string]any{}, nil
	})
	for _, m := range []string{"auth.import", "ping"} {
		if err := client.Call(context.Background(), m, map[string]any{"token": "x"}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !seen["auth.import"] || seen["ping"] {
		t.Fatalf("sensitive flags = %+v", seen)
	}
}

func TestErrorTextIsRedactedBeforeItReachesTheClient(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("leaky", func(_ context.Context, call *Call) (any, error) {
		return nil, ops.New(ops.CategoryBackend, "gateway rejected Bearer sk-ant-oat01-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 for token=sk-ant-api03-ZYXWVUTSRQPONMLKJIHGFEDCBA9876543210\x1b[31m").
			WithRemediation("retry with api_key=sk-live-1234567890abcdefghij")
	})
	err := client.Call(context.Background(), "leaky", nil, nil, nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	text := err.Error()
	for _, leak := range []string{"sk-ant-oat01", "sk-ant-api03", "sk-live-1234", "\x1b"} {
		if strings.Contains(text, leak) {
			t.Fatalf("error leaked %q: %s", leak, text)
		}
	}
	if !strings.Contains(text, "[REDACTED]") || ops.CategoryOf(err) != ops.CategoryBackend {
		t.Fatalf("redacted error = %s", text)
	}
}

func TestProgressKeepsTheDeadlineAlive(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	srv.Handle("long", func(ctx context.Context, call *Call) (any, error) {
		// Five progress frames 60 ms apart under a 150 ms timeout: the call
		// outlives the timeout as long as the daemon keeps talking.
		for i := 1; i <= 5; i++ {
			time.Sleep(60 * time.Millisecond)
			if err := call.Progress(Progress{Stage: "loading", Percent: i * 20}); err != nil {
				return nil, err
			}
		}
		return "loaded", nil
	})
	var out string
	if err := client.Call(context.Background(), "long", nil, &out, &CallOptions{Timeout: 150 * time.Millisecond}); err != nil || out != "loaded" {
		t.Fatalf("err=%v out=%q", err, out)
	}
	// Silence still trips the timeout.
	srv.Handle("silent", func(ctx context.Context, call *Call) (any, error) {
		time.Sleep(300 * time.Millisecond)
		return "late", nil
	})
	if err := client.Call(context.Background(), "silent", nil, &out, &CallOptions{Timeout: 100 * time.Millisecond}); err == nil {
		t.Fatal("a silent daemon must still time out")
	}
}

// TestStartupGateAnswersInsteadOfRefusingTheConnection covers the window
// after a daemon restart: the socket is bound before reconciliation finishes,
// so a client gets a precondition error naming the reason instead of a
// connection failure, while methods marked DuringStartup answer normally.
func TestStartupGateAnswersInsteadOfRefusingTheConnection(t *testing.T) {
	srv, client := startServer(t, allowAll{RoleOperator})
	var ready atomic.Bool
	srv.Ready = func() error {
		if ready.Load() {
			return nil
		}
		return ops.New(ops.CategoryPrecondition, "smithd is starting up and still reconciling sandboxes").WithCode(CodeStartingUp)
	}
	gated := 0
	srv.Handle("sandbox.list", func(ctx context.Context, call *Call) (any, error) {
		gated++
		return "listed", nil
	})
	srv.Handle("system.info", func(ctx context.Context, call *Call) (any, error) {
		return "info", nil
	}, DuringStartup())
	srv.Handle("unauthorized", func(ctx context.Context, call *Call) (any, error) {
		return nil, nil
	}, WithRoles(RoleRemoteOperator))

	var out string
	err := client.Call(context.Background(), "sandbox.list", nil, &out, nil)
	if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("a gated method must report a precondition: %v", err)
	}
	// The code crosses the socket, so a client can tell "wait and retry"
	// apart from any other precondition without matching the message.
	if ops.CodeOf(err) != CodeStartingUp {
		t.Fatalf("the startup refusal must carry its code: %q", ops.CodeOf(err))
	}
	if gated != 0 {
		t.Fatal("the handler must not run while the daemon is starting up")
	}
	if err := client.Call(context.Background(), "system.info", nil, &out, nil); err != nil || out != "info" {
		t.Fatalf("system.info must answer during startup: %v %q", err, out)
	}
	// Role and method checks still come first, so a client learns the real
	// reason rather than a startup message.
	if err := client.Call(context.Background(), "unauthorized", nil, &out, nil); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("role check must precede the gate: %v", err)
	}
	if err := client.Call(context.Background(), "no.such.method", nil, &out, nil); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown method must precede the gate: %v", err)
	}

	ready.Store(true)
	if err := client.Call(context.Background(), "sandbox.list", nil, &out, nil); err != nil || out != "listed" || gated != 1 {
		t.Fatalf("after startup the method must run: %v %q calls=%d", err, out, gated)
	}
}

// partWriter takes part of the first write and fails.
type partWriter struct{ io.Reader }

func (partWriter) Write(p []byte) (int, error) { return len(p) / 2, errors.New("broken pipe") }
func (partWriter) Close() error                { return nil }

// nothingWriter takes nothing and fails.
type nothingWriter struct{ io.Reader }

func (nothingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (nothingWriter) Close() error              { return nil }

// TestARequestPartlySentIsNotUnsent: a write that failed after part of a
// request went out may still reach the peer as a request; only a write
// that sent nothing is "not sent".
func TestARequestPartlySentIsNotUnsent(t *testing.T) {
	ctx := context.Background()
	err := NewClient(partWriter{strings.NewReader("")}).Call(ctx, "system.gc", nil, nil, &CallOptions{Timeout: time.Second})
	if err == nil || !errors.Is(err, ErrTransport) || errors.Is(err, ErrNotSent) {
		t.Fatalf("a request partly written = %v", err)
	}
	err = NewClient(nothingWriter{strings.NewReader("")}).Call(ctx, "system.gc", nil, nil, &CallOptions{Timeout: time.Second})
	if err == nil || !errors.Is(err, ErrNotSent) {
		t.Fatalf("a request not written at all = %v", err)
	}
}
