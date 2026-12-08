package client

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
)

// testControlServer serves one handler on a socket in a temporary
// directory and returns a dialer that counts its dials.
func testControlServer(t *testing.T, handler func(ctx context.Context, call *control.Call) (any, error)) (dial Dialer, dials *int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.sock")
	srv := control.NewServer(&control.GroupAuthorizer{ExtraOperatorUIDs: []uint32{uint32(os.Getuid())}}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	srv.Handle("op", handler)
	ln, err := control.ListenUnix(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, ln) }()
	n := 0
	return func(ctx context.Context) (*control.Client, func() error, error) {
		n++
		c, err := control.Dial(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	}, &n
}

// TestCallPrefersTransportDiagnosisOnlyForTransportFailures pins the rule
// that a daemon-side error is reported as is, while a dead channel is
// explained by the transport (for example ssh's classified failure).
func TestCallPrefersTransportDiagnosisOnlyForTransportFailures(t *testing.T) {
	dial, _ := testControlServer(t, func(ctx context.Context, call *control.Call) (any, error) {
		return nil, ops.New(ops.CategoryBackend, "volume is in use")
	})
	ctx := context.Background()
	c, _, err := dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	transportErr := ops.New(ops.CategoryPrecondition, "the workstation is unreachable")
	cl := &Session{conn: &conn{dial: dial, c: c, closer: func() error { return transportErr }}, key: "k"}
	err = cl.Call(ctx, "op", nil, nil, nil, time.Second)
	if ops.CategoryOf(err) != ops.CategoryBackend || err.Error() != "backend_failure: volume is in use" {
		t.Fatalf("daemon error must survive: %v", err)
	}
	_ = c.Close()
	err = cl.Call(ctx, "op", nil, nil, nil, time.Second)
	if err != transportErr { //nolint:errorlint // identity check on purpose
		t.Fatalf("dead channel must be explained by the transport, got %v", err)
	}
}

// TestSessionRedialsAfterReleaseAndWhenStale pins the connection model of
// ADR-0030's long prompts: a released connection is dialed again by the
// next call, so is one that sat idle past the daemon's limit, and a scoped
// copy shares the transport with the original.
func TestSessionRedialsAfterReleaseAndWhenStale(t *testing.T) {
	dial, dials := testControlServer(t, func(ctx context.Context, call *control.Call) (any, error) {
		return map[string]string{"ok": "yes"}, nil
	})
	ctx := context.Background()
	now := time.Now()
	cl := &Session{conn: &conn{dial: dial, now: func() time.Time { return now }}, key: "k"}
	var out map[string]string
	if err := cl.Call(ctx, "op", nil, &out, nil, time.Second); err != nil || out["ok"] != "yes" {
		t.Fatalf("first call: %v %v", err, out)
	}
	if *dials != 1 {
		t.Fatalf("first call dials once, got %d", *dials)
	}
	cl.Release()
	if err := cl.Scoped("x").Call(ctx, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatalf("call after release: %v", err)
	}
	if *dials != 2 {
		t.Fatalf("a released connection is dialed again, got %d dials", *dials)
	}
	if err := cl.Call(ctx, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatalf("call on a live connection: %v", err)
	}
	if *dials != 2 {
		t.Fatalf("a live connection is reused, got %d dials", *dials)
	}
	now = now.Add(StaleAfter + time.Second)
	if err := cl.Call(ctx, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatalf("call on a stale connection: %v", err)
	}
	if *dials != 3 {
		t.Fatalf("a stale connection is dialed again, got %d dials", *dials)
	}
	cl.Close()
	cl.Close()
}

// TestSessionResendsARequestTheTransportNeverCarried pins the one retry: a
// request written into a connection this side already closed never reached
// the daemon, so it is sent again over a new one.
func TestSessionResendsARequestTheTransportNeverCarried(t *testing.T) {
	dial, dials := testControlServer(t, func(ctx context.Context, call *control.Call) (any, error) {
		return nil, nil
	})
	ctx := context.Background()
	c, closer, err := dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cl := &Session{conn: &conn{dial: dial, c: c, closer: closer}, key: "k"}
	_ = c.Close()
	if err := cl.Call(ctx, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatalf("the request is sent again over a new connection: %v", err)
	}
	if *dials != 2 {
		t.Fatalf("expected one re-dial, got %d dials", *dials)
	}
}

// TestVersionSkewExplainsItself: after the sandbox rename every control
// method changed name at once, so a client talking to the daemon installed
// before the apply gets "unknown method". That must read as a version skew
// with the fix, not as a missing feature.
func TestVersionSkewExplainsItself(t *testing.T) {
	err := SkewError("sandbox.list", ops.New(ops.CategoryNotFound, "unknown method sandbox.list"))
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "sandbox.list") {
		t.Fatalf("skew error = %v", err)
	}
	var oe *ops.Error
	if !errors.As(err, &oe) || !strings.Contains(oe.Remediation, "install --apply") {
		t.Fatalf("remediation = %v", err)
	}
	if SkewError("sandbox.list", errors.New("boom")) != nil {
		t.Fatal("an unrelated error must pass through untouched")
	}
	// Only the daemon's own wording, whole and of its category, is a skew:
	// a refusal that quotes a name a sandbox chose can hold the same words.
	for _, other := range []error{
		ops.New(ops.CategoryInvalidInput, `"invalid parameters for sandbox.export: json: unknown field \"download\"" is 600000000 bytes, above the export limit`),
		ops.New(ops.CategoryNotFound, "sandbox unknown method sandbox.list not found"),
		ops.New(ops.CategoryNotFound, "sandbox ghost not found"),
		ops.New(ops.CategoryConflict, "unknown method sandbox.list"),
		ops.New(ops.CategoryInvalidInput, `invalid parameters for sandbox.create: json: unknown field "download"`),
	} {
		if skew := SkewError("sandbox.list", other); skew != nil {
			t.Errorf("%v was taken for a skew: %v", other, skew)
		}
		if skew := SkewError("sandbox.export", other); skew != nil {
			t.Errorf("%v was taken for a skew of sandbox.export: %v", other, skew)
		}
	}
	if skew := SkewError("sandbox.export", ops.New(ops.CategoryInvalidInput, `invalid parameters for sandbox.export: json: unknown field "download"`)); ops.Coerce(skew).Code != CodeDaemonOlder {
		t.Fatalf("an unknown parameter = %v", skew)
	}
	if SkewError("sandbox.list", nil) != nil {
		t.Fatal("no error, no skew")
	}
	// A daemon older than a new request parameter (ADR-0021 added
	// git_identity to sandbox.create) refuses it as an unknown field.
	old := ops.New(ops.CategoryInvalidInput, `invalid parameters for sandbox.create: json: unknown field "git_identity"`)
	err = SkewError("sandbox.create", old)
	if ops.CategoryOf(err) != ops.CategoryPrecondition || !strings.Contains(err.Error(), "does not know the parameter git_identity of sandbox.create") {
		t.Fatalf("unknown field skew = %v", err)
	}
	if SkewError("sandbox.list", old) != nil {
		t.Fatal("an unknown field of another method is not this call's skew")
	}
}

// TestALongCallIsNotClosedAsStale pins the concurrent case of a desktop
// front end: a call that runs for longer than the stale limit keeps its
// connection when another goroutine calls on the same session meanwhile.
func TestALongCallIsNotClosedAsStale(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	path := filepath.Join(t.TempDir(), "c.sock")
	srv := control.NewServer(&control.GroupAuthorizer{ExtraOperatorUIDs: []uint32{uint32(os.Getuid())}}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	srv.Handle("slow", func(ctx context.Context, call *control.Call) (any, error) {
		close(started)
		<-finish
		return map[string]string{"ok": "slow"}, nil
	})
	ln, err := control.ListenUnix(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx, ln) }()

	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	dials := 0
	s := &Session{conn: &conn{now: clock, dial: func(ctx context.Context) (*control.Client, func() error, error) {
		mu.Lock()
		dials++
		mu.Unlock()
		c, err := control.Dial(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return c, c.Close, nil
	}}, key: "k"}
	// One finished call, so that the connection has a last use to age.
	srv.Handle("op", func(ctx context.Context, call *control.Call) (any, error) { return nil, nil })
	if err := s.Call(ctx, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatal(err)
	}
	slow := make(chan error, 1)
	go func() {
		var out map[string]string
		err := s.Call(ctx, "slow", nil, &out, nil, time.Minute)
		if err == nil && out["ok"] != "slow" {
			err = errors.New("wrong result")
		}
		slow <- err
	}()
	<-started
	mu.Lock()
	now = now.Add(StaleAfter + time.Minute)
	mu.Unlock()
	// A second call on the same session while the first one runs: it must
	// not close the connection under it. It waits for the protocol's turn.
	second := make(chan error, 1)
	go func() { second <- s.Scoped("x").Call(ctx, "op", nil, nil, nil, time.Minute) }()
	time.Sleep(50 * time.Millisecond)
	close(finish)
	if err := <-slow; err != nil {
		t.Fatalf("the long call lost its connection: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second call: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if dials != 1 {
		t.Fatalf("one connection carries both calls, got %d dials", dials)
	}
}

// TestATransportOutlivesTheCallThatDialedIt pins what a poller relies on:
// the context of the call that dialed may end, the transport stays, and it
// ends when the session is closed. The SSH transport kills its ssh process
// with the context it was dialed with.
func TestATransportOutlivesTheCallThatDialedIt(t *testing.T) {
	dial, dials := testControlServer(t, func(ctx context.Context, call *control.Call) (any, error) { return nil, nil })
	var transport context.Context
	s := NewSession(func(ctx context.Context) (*control.Client, func() error, error) {
		transport = ctx
		return dial(ctx)
	})
	first, cancel := context.WithCancel(context.Background())
	if err := s.Call(first, "op", nil, nil, nil, time.Second); err != nil {
		t.Fatal(err)
	}
	cancel()
	if transport.Err() != nil {
		t.Fatal("the transport ended with the call that dialed it")
	}
	if err := s.Call(context.Background(), "op", nil, nil, nil, time.Second); err != nil {
		t.Fatalf("a later call on the same session: %v", err)
	}
	if *dials != 1 {
		t.Fatalf("the transport was dialed again: %d dials", *dials)
	}
	s.Close()
	if transport.Err() == nil {
		t.Fatal("closing the session left the transport's context open")
	}
}

// TestACancelledCallEndsItsTransport: the transport outlives the call that
// dialed it, but not a call that was cancelled while it ran on it. Over
// SSH nothing else would end the ssh process, and the call would wait for
// the daemon's answer although nobody listens any more.
func TestACancelledCallEndsItsTransport(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(leave) })
	path := filepath.Join(t.TempDir(), "c.sock")
	srv := control.NewServer(&control.GroupAuthorizer{ExtraOperatorUIDs: []uint32{uint32(os.Getuid())}}, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	srv.Handle("slow", func(ctx context.Context, call *control.Call) (any, error) {
		close(entered)
		<-leave
		return nil, nil
	})
	ln, err := control.ListenUnix(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	serve, stopServer := context.WithCancel(context.Background())
	t.Cleanup(stopServer)
	go func() { _ = srv.Serve(serve, ln) }()

	closed := make(chan struct{})
	s := NewSession(func(ctx context.Context) (*control.Client, func() error, error) {
		c, err := control.Dial(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return c, func() error { close(closed); return c.Close() }, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- s.Call(ctx, "slow", nil, nil, nil, time.Minute) }()
	<-entered
	cancel()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the transport of a cancelled call stayed open")
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("a cancelled call reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a cancelled call did not return")
	}
}
