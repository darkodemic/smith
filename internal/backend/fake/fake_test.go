package fake

import (
	"context"
	"errors"
	"testing"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/ops"
)

func spec(id string) backend.SandboxSpec {
	return backend.SandboxSpec{SandboxID: id, RunID: "r1", Name: "demo", Image: "img", Profile: backend.ProfileHeadless, User: "dev", Workspace: "/workspace", Home: "/home/dev",
		Volumes: []backend.VolumeSpec{{Name: "smith-" + id + "-workspace", MountPath: "/workspace"}, {Name: "smith-" + id + "-home", MountPath: "/home/dev"}},
		Labels:  map[string]string{"smith.session": id}}
}

func TestLifecycleAndPolicy(t *testing.T) {
	ctx := context.Background()
	b := New()
	b.AddImage("img", "sha256:1")
	if _, err := b.ResolveImage(ctx, "missing"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("missing image: %v", err)
	}
	sp := spec("s1")
	if _, err := b.Provision(ctx, sp); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("provision before volumes must fail: %v", err)
	}
	if err := b.EnsureVolumes(ctx, sp); err != nil {
		t.Fatal(err)
	}
	other := spec("s2")
	other.Volumes = sp.Volumes
	if err := b.EnsureVolumes(ctx, other); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("volumes of another sandbox must conflict: %v", err)
	}
	bad := sp
	bad.ServiceCapabilities = []string{"SETUID"}
	if _, err := b.Provision(ctx, bad); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("headless with caps must be policy_denied: %v", err)
	}
	bad = sp
	bad.Profile = backend.ProfileInteractive
	bad.ServiceCapabilities = []string{"SYS_ADMIN"}
	if _, err := b.Provision(ctx, bad); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("SYS_ADMIN must be policy_denied: %v", err)
	}
	bad = sp
	bad.Mounts = []backend.MountSpec{{HostPath: "/home/alice/.ssh", ContainerPath: "/x"}}
	if _, err := b.Provision(ctx, bad); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("host path outside state dir must be policy_denied: %v", err)
	}
	ref, err := b.Provision(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := b.Inspect(ctx, ref)
	if st.State != backend.RuntimeCreated {
		t.Fatalf("state = %s", st.State)
	}
	ex := b.Executor(ref)
	if _, err := ex.Exec(ctx, backend.Command{Argv: []string{"/bin/true"}}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("exec on a created runtime must conflict: %v", err)
	}
	if err := b.Start(ctx, ref); err != nil {
		t.Fatal(err)
	}
	res, err := ex.Exec(ctx, backend.Command{Argv: []string{"/bin/true"}})
	if err != nil || res.ExitCode != 127 {
		t.Fatalf("unhandled command should be exit 127: %+v %v", res, err)
	}
	b.Handle("/bin/echo", func(ctx context.Context, rt *Runtime, cmd backend.Command) (backend.ExecResult, error) {
		return backend.ExecResult{Stdout: []byte(cmd.Argv[1])}, nil
	})
	res, err = ex.Exec(ctx, backend.Command{Argv: []string{"/bin/echo", "hi"}})
	if err != nil || string(res.Stdout) != "hi" {
		t.Fatalf("handler: %+v %v", res, err)
	}
	if _, err := ex.Stream(ctx, backend.Command{Argv: []string{"x"}}); ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("stream: %v", err)
	}
	if err := b.Pause(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, ref, backend.StopMode{}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("stop while paused must conflict: %v", err)
	}
	if err := b.Unpause(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(ctx, ref, backend.StopMode{Force: true}); err != nil {
		t.Fatal(err)
	}
	st, _ = b.Inspect(ctx, ref)
	if st.State != backend.RuntimeExited || st.ExitCode != 137 {
		t.Fatalf("after force stop: %+v", st)
	}
	if err := b.DestroyVolumes(ctx, "s1", []string{"smith-s1-home"}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("attached volume must conflict: %v", err)
	}
	if err := b.DestroyRuntime(ctx, ref); err != nil {
		t.Fatal(err)
	}
	st, err = b.Inspect(ctx, ref)
	if err != nil || st.State != backend.RuntimeMissing {
		t.Fatalf("missing runtime: %+v %v", st, err)
	}
	if err := b.DestroyVolumes(ctx, "s2", []string{"smith-s1-home"}); ops.CategoryOf(err) != ops.CategoryPolicy {
		t.Fatalf("foreign volume must be policy_denied: %v", err)
	}
	if err := b.DestroyVolumes(ctx, "s1", []string{"smith-s1-home", "smith-s1-workspace"}); err != nil {
		t.Fatal(err)
	}
	if len(b.VolumeNames()) != 0 {
		t.Fatalf("volumes remain: %v", b.VolumeNames())
	}
}

func TestFailureInjectionAndRecording(t *testing.T) {
	ctx := context.Background()
	b := New()
	boom := errors.New("boom")
	b.FailNext("Probe", boom)
	if _, err := b.Probe(ctx); !errors.Is(err, boom) {
		t.Fatalf("FailNext: %v", err)
	}
	if _, err := b.Probe(ctx); err != nil {
		t.Fatalf("FailNext must fire once: %v", err)
	}
	b.FailAlways("ListRuntimes", boom)
	for i := 0; i < 2; i++ {
		if _, err := b.ListRuntimes(ctx); !errors.Is(err, boom) {
			t.Fatalf("FailAlways: %v", err)
		}
	}
	b.ClearFailures()
	if _, err := b.ListRuntimes(ctx); err != nil {
		t.Fatal(err)
	}
	if b.CallCount("Probe") != 2 || b.CallCount("ListRuntimes") != 3 {
		t.Fatalf("calls = %v", b.Calls())
	}
	b.InjectRuntime("orphan", map[string]string{"smith.session": "ghost"})
	list, _ := b.ListRuntimes(ctx)
	if len(list) != 1 || list[0].SandboxID != "ghost" {
		t.Fatalf("injected runtime: %v", list)
	}
	b.ResetCalls()
	if len(b.Calls()) != 0 {
		t.Fatal("ResetCalls")
	}
}
