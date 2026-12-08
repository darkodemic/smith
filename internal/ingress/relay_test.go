package ingress

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

// echoStream simulates smith-connect talking to an echo server: everything
// written is read back, uppercased, until the write side is closed.
type echoStream struct {
	r, w   *io.PipeReader
	pw, ww *io.PipeWriter
	done   chan struct{}
	once   sync.Once
}

func newEchoStream() *echoStream {
	inR, inW := io.Pipe()   // relay writes here (stdin of smith-connect)
	outR, outW := io.Pipe() // relay reads here (stdout of smith-connect)
	s := &echoStream{r: outR, w: inR, pw: inW, ww: outW, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		buf := make([]byte, 1024)
		for {
			n, err := inR.Read(buf)
			if n > 0 {
				_, _ = outW.Write([]byte(strings.ToUpper(string(buf[:n]))))
			}
			if err != nil {
				_ = outW.Close()
				return
			}
		}
	}()
	return s
}

func (s *echoStream) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *echoStream) Write(p []byte) (int, error) { return s.pw.Write(p) }
func (s *echoStream) CloseWrite() error           { s.once.Do(func() { _ = s.pw.Close() }); return nil }
func (s *echoStream) Close() error {
	_ = s.CloseWrite()
	_ = s.r.Close()
	return nil
}
func (s *echoStream) Wait(ctx context.Context) (int, error) {
	select {
	case <-s.done:
		return 0, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

type fakeExec struct {
	mu    sync.Mutex
	argvs [][]string
	users []string
	fail  bool
}

func (f *fakeExec) Exec(context.Context, backend.Command) (backend.ExecResult, error) {
	return backend.ExecResult{}, ops.New(ops.CategoryUnsupported, "not used")
}

func (f *fakeExec) Stream(ctx context.Context, cmd backend.Command) (backend.Stream, error) {
	f.mu.Lock()
	f.argvs = append(f.argvs, cmd.Argv)
	f.users = append(f.users, cmd.User)
	f.mu.Unlock()
	if f.fail {
		return nil, ops.New(ops.CategoryBackend, "exec unavailable")
	}
	return newEchoStream(), nil
}

// recorder collects audit events safely across goroutines.
type recorder struct {
	mu     sync.Mutex
	events []Event
}

func (rec *recorder) add(e Event) {
	rec.mu.Lock()
	rec.events = append(rec.events, e)
	rec.mu.Unlock()
}

func (rec *recorder) snapshot() []Event {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := make([]Event, len(rec.events))
	copy(out, rec.events)
	return out
}

func (rec *recorder) waitFor(n int, d time.Duration) []Event {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if evs := rec.snapshot(); len(evs) >= n {
			return evs
		}
		time.Sleep(10 * time.Millisecond)
	}
	return rec.snapshot()
}

func startRelay(t *testing.T, r *Relay) (string, *recorder) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	r.Audit = rec.add
	r.Listen = ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = r.Serve(ctx, ln) }()
	return ln.Addr().String(), rec
}

func TestRelayValidation(t *testing.T) {
	r := &Relay{Listen: "0.0.0.0:22101", Exec: &fakeExec{}, SandboxPort: 2222}
	if err := r.Validate(); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("non-loopback must be policy_denied, got %v", err)
	}
	r = &Relay{Listen: "127.0.0.1:22101", Exec: &fakeExec{}}
	if err := r.Validate(); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("missing port must be invalid_input, got %v", err)
	}
	r = &Relay{Listen: "127.0.0.1:22101", Exec: &fakeExec{}, SandboxPort: 2222}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.argv(), " "); got != DefaultConnectPath+" 127.0.0.1 2222" {
		t.Fatalf("argv = %q", got)
	}
}

func TestRelaySplicesBothDirections(t *testing.T) {
	fx := &fakeExec{}
	r := &Relay{SandboxID: "s1", Exec: fx, SandboxPort: 2222}
	addr, events := startRelay(t, r)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("hello relay")); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.TCPConn).CloseWrite()
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "HELLO RELAY" {
		t.Fatalf("got %q", got)
	}
	_ = conn.Close()
	evs := events.waitFor(1, 3*time.Second)
	if len(evs) != 1 {
		t.Fatalf("events = %+v", evs)
	}
	ev := evs[0]
	if ev.BytesIn != 11 || ev.BytesOut != 11 || ev.ExitCode != 0 || ev.SandboxID != "s1" {
		t.Fatalf("event = %+v", ev)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.users) != 1 || fx.users[0] != "dev" || fx.argvs[0][0] != DefaultConnectPath {
		t.Fatalf("exec = %v %v", fx.users, fx.argvs)
	}
}

func TestRelayLimitAndDisconnect(t *testing.T) {
	r := &Relay{SandboxID: "s2", Exec: &fakeExec{}, SandboxPort: 2222, MaxConns: 1}
	addr, events := startRelay(t, r)
	c1, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c1.Close() }()
	if _, err := c1.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1)
	if _, err := io.ReadFull(c1, buf); err != nil || buf[0] != 'X' {
		t.Fatalf("first connection broken: %v %q", err, buf)
	}
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c2.Read(buf); err == nil {
		t.Fatal("second connection should have been closed by the limit")
	}
	_ = c2.Close()
	if n := r.Active(); n != 1 {
		t.Fatalf("active = %d", n)
	}
	if closed := r.Disconnect("test"); closed != 1 {
		t.Fatalf("Disconnect closed %d", closed)
	}
	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c1.Read(buf); err == nil {
		t.Fatal("first connection should be closed after Disconnect")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && r.Active() != 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if r.Active() != 0 {
		t.Fatalf("active after disconnect = %d", r.Active())
	}
	found := false
	for _, e := range events.waitFor(2, 3*time.Second) {
		if e.Reason == "connection limit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a connection-limit audit event, got %+v", events.snapshot())
	}
}

func TestRelayExecFailureIsAudited(t *testing.T) {
	r := &Relay{SandboxID: "s3", Exec: &fakeExec{fail: true}, SandboxPort: 2222}
	addr, events := startRelay(t, r)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("connection should close when exec fails")
	}
	_ = conn.Close()
	evs := events.waitFor(1, 3*time.Second)
	if len(evs) != 1 || evs[0].ExitCode != -1 || !strings.Contains(evs[0].Reason, "exec failed") {
		t.Fatalf("events = %+v", evs)
	}
}
