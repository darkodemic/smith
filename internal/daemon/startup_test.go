package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/user"
	"strconv"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/backend/fake"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/ops"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// probeBackend fails Probe a fixed number of times before succeeding, so the
// boot race with the rootless docker socket can be described exactly.
type probeBackend struct {
	backend.Backend
	failures int
	err      error
	calls    int
}

func (p *probeBackend) Probe(context.Context) (backend.Capabilities, error) {
	p.calls++
	if p.calls <= p.failures {
		return backend.Capabilities{}, p.err
	}
	return backend.Capabilities{Backend: "fake", Rootless: true}, nil
}

func TestWaitForBackendRetriesWhileTheSocketIsMissing(t *testing.T) {
	notYet := ops.New(ops.CategoryPrecondition, "docker socket not accessible: /run/user/997/docker.sock").WithCode(backend.CodeSocketMissing)
	be := &probeBackend{Backend: fake.New(), failures: 2, err: notYet}
	caps, err := waitForBackend(context.Background(), be, 30*time.Second, quietLogger(), notYet)
	if err != nil {
		t.Fatalf("the wait must outlast a socket that appears late: %v", err)
	}
	if !caps.Rootless || be.calls != 3 {
		t.Fatalf("caps = %+v after %d probes", caps, be.calls)
	}
}

func TestWaitForBackendRefusesAForeignDaemonImmediately(t *testing.T) {
	// A socket owned by another UID is a policy failure: waiting cannot fix
	// it, and smithd must say so on the first probe.
	wrongOwner := ops.New(ops.CategoryPolicy, "docker socket is owned by UID 0, expected 997")
	be := &probeBackend{Backend: fake.New(), failures: 0, err: wrongOwner}
	if _, err := waitForBackend(context.Background(), be, time.Minute, quietLogger(), wrongOwner); err == nil {
		t.Fatal("a foreign daemon must be refused")
	} else if ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("category = %s", ops.CategoryOf(err))
	}
	if be.calls != 0 {
		t.Fatalf("no retry may happen: %d probes", be.calls)
	}
}

func TestWaitForBackendRefusesAnotherPreconditionImmediately(t *testing.T) {
	// The VM backend's probe fails as a precondition too (a device the
	// runtime account cannot open), but no wait fixes it, and retrying it
	// under "waiting for the docker socket" hid the real text for the
	// whole wait on the reference host (T2, 13 November 2026).
	devices := ops.New(ops.CategoryPrecondition, "the runtime account cannot open /dev/kvm and /dev/vhost-vsock from its user manager")
	be := &probeBackend{Backend: fake.New(), failures: 1000, err: devices}
	_, err := waitForBackend(context.Background(), be, time.Minute, quietLogger(), devices)
	if err == nil || !errors.Is(err, devices) {
		t.Fatalf("the device failure must come back unchanged: %v", err)
	}
	if be.calls != 0 {
		t.Fatalf("no retry may happen: %d probes", be.calls)
	}
}

func TestWaitForBackendGivesUpAtTheDeadlineAndCanBeDisabled(t *testing.T) {
	notYet := ops.New(ops.CategoryPrecondition, "docker socket not accessible").WithCode(backend.CodeSocketMissing)
	be := &probeBackend{Backend: fake.New(), failures: 1000, err: notYet}
	start := time.Now()
	if _, err := waitForBackend(context.Background(), be, 1500*time.Millisecond, quietLogger(), notYet); err == nil {
		t.Fatal("the wait must end")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the deadline was not honoured: %s", elapsed)
	}
	be.calls = 0
	if _, err := waitForBackend(context.Background(), be, -1, quietLogger(), notYet); err == nil || be.calls != 0 {
		t.Fatalf("a negative wait disables waiting: err=%v probes=%d", err, be.calls)
	}
}

func TestWaitForBackendStopsWhenTheDaemonIsAskedToStop(t *testing.T) {
	notYet := ops.New(ops.CategoryPrecondition, "docker socket not accessible").WithCode(backend.CodeSocketMissing)
	be := &probeBackend{Backend: fake.New(), failures: 1000, err: notYet}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitForBackend(ctx, be, time.Hour, quietLogger(), notYet); err == nil {
		t.Fatal("a cancelled start must not wait")
	}
}

// TestAuthorizerRefusesAnUnknownRelayAccountInProduction covers the widening
// that would otherwise be silent: the relay account setup created is a member
// of smith-control, so if the configured name does not resolve, its
// connections would be granted the full operator role by group membership
// instead of the restricted remote-operator role.
func TestAuthorizerRefusesAnUnknownRelayAccountInProduction(t *testing.T) {
	cfg := config.Default()
	cfg.RemoteControl.Account = "smith-operator"
	d := &Daemon{cfg: cfg, logger: quietLogger()}

	oldGroup, oldUser := lookupGroup, lookupUser
	defer func() { lookupGroup, lookupUser = oldGroup, oldUser }()

	// A production install: the control group exists, the account does not.
	lookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "1500", Name: "smith-control"}, nil }
	lookupUser = func(string) (*user.User, error) { return nil, errors.New("unknown user") }
	if _, err := d.authorizer("smith-control"); err == nil {
		t.Fatal("an unresolvable relay account must refuse the start")
	} else if ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("category = %s (%v)", ops.CategoryOf(err), err)
	}

	// A development host has no control group, so nothing can be widened by
	// group membership and the daemon starts with the role disabled.
	lookupGroup = func(string) (*user.Group, error) { return nil, errors.New("unknown group") }
	a, err := d.authorizer("smith-control")
	if err != nil {
		t.Fatalf("a development host must still start: %v", err)
	}
	ga, ok := a.(*control.GroupAuthorizer)
	if !ok {
		t.Fatalf("authorizer type = %T", a)
	}
	if ga.RemoteEnabled {
		t.Fatal("the remote operator role must be disabled when the account is missing")
	}

	// Both present: the role is enabled with that account's UID.
	lookupGroup = func(string) (*user.Group, error) { return &user.Group{Gid: "1500"}, nil }
	lookupUser = func(string) (*user.User, error) { return &user.User{Uid: "1501"}, nil }
	a, err = d.authorizer("smith-control")
	if err != nil {
		t.Fatal(err)
	}
	ga = a.(*control.GroupAuthorizer)
	if !ga.RemoteEnabled || ga.RemoteOperatorUID != 1501 || ga.ControlGID != 1500 {
		t.Fatalf("authorizer = %+v", ga)
	}
	if strconv.Itoa(int(ga.RemoteOperatorUID)) != "1501" {
		t.Fatal("uid parse")
	}
}
