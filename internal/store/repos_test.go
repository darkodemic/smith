package store

import (
	"context"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// TestProjectAndSandboxReposRoundTrip covers migration 0011: the ordered
// project list with its primary, the per-sandbox status rows and the task
// columns that only their own methods write.
func TestProjectAndSandboxReposRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	p := &Project{ID: "p1", Name: "acme", PolicyRevision: 1, CreatedAt: now, UpdatedAt: now}
	if err := s.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	repos := []ProjectRepo{{Name: "api", URL: "https://github.com/acme/api", Ref: "main", Primary: true}, {Name: "web", URL: "https://github.com/acme/web"}}
	if err := s.SetProjectRepos(ctx, "p1", repos); err != nil {
		t.Fatal(err)
	}
	got, err := s.ProjectRepos(ctx, "p1")
	if err != nil || len(got) != 2 || got[0].Name != "api" || !got[0].Primary || got[0].Position != 0 || got[1].Name != "web" || got[1].Position != 1 || got[1].Primary {
		t.Fatalf("project repos = %+v %v", got, err)
	}
	// Replacing the list drops rows that are no longer in it.
	if err := s.SetProjectRepos(ctx, "p1", repos[1:]); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.ProjectRepos(ctx, "p1"); len(got) != 1 || got[0].Name != "web" {
		t.Fatalf("replaced repos = %+v", got)
	}
	// Duplicate names within one project are refused by the schema.
	if err := s.SetProjectRepos(ctx, "p1", []ProjectRepo{{Name: "x", URL: "https://a/x"}, {Name: "x", URL: "https://b/x"}}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("duplicate names = %v", err)
	}
	if got, _ = s.ProjectRepos(ctx, "p1"); len(got) != 1 {
		t.Fatalf("a failed replace must leave the previous list: %+v", got)
	}

	sess := sampleSandbox("s1", "demo")
	if err := s.CreateSandbox(ctx, sess); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSandboxRepos(ctx, "s1", []SandboxRepo{{Name: "api", URL: "https://github.com/acme/api", Ref: "main", Primary: true}, {Name: "web", URL: "https://github.com/acme/web"}}, now); err != nil {
		t.Fatal(err)
	}
	sr, err := s.SandboxRepos(ctx, "s1")
	if err != nil || len(sr) != 2 || sr[0].Status != RepoStatusPending || sr[1].Status != RepoStatusPending || !sr[0].Primary || len(sr[0].Warnings) != 0 {
		t.Fatalf("sandbox repos = %+v %v", sr, err)
	}
	if err := s.UpdateSandboxRepoStatus(ctx, "s1", "api", RepoStatusCloned, "", []string{"repository has a .gitmodules file; submodules were not fetched"}, "abc123", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSandboxRepoStatus(ctx, "s1", "web", RepoStatusFailed, "git clone exited 128: could not resolve host", nil, "", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateSandboxRepoStatus(ctx, "s1", "ghost", RepoStatusFailed, "", nil, "", now); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("unknown repo = %v", err)
	}
	sr, _ = s.SandboxRepos(ctx, "s1")
	if sr[0].Status != RepoStatusCloned || sr[0].Head != "abc123" || len(sr[0].Warnings) != 1 || sr[1].Status != RepoStatusFailed || sr[1].Reason == "" || !sr[0].UpdatedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("updated repos = %+v", sr)
	}

	// The task is read with the sandbox but written only by its own methods;
	// UpdateSandbox with a stale value cannot clobber it.
	if err := s.SetSandboxTask(ctx, "s1", "hello task\nline two", now); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.GetSandbox(ctx, "s1")
	if err != nil || loaded.Task != "hello task\nline two" || loaded.TaskSetAt == nil || !loaded.TaskSetAt.Equal(now) || loaded.TaskHandedAt != nil {
		t.Fatalf("task after set = %+v %v", loaded, err)
	}
	stale := sampleSandbox("s1", "demo")
	stale.UpdatedAt = now.Add(time.Hour)
	if err := s.UpdateSandbox(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSandboxTaskHanded(ctx, "s1", now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	loaded, _ = s.GetSandbox(ctx, "s1")
	if loaded.Task != "hello task\nline two" || loaded.TaskHandedAt == nil || !loaded.TaskHandedAt.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("task after update and hand-over = %+v", loaded)
	}
	// Setting a new task resets the hand-over marker; clearing removes it.
	if err := s.SetSandboxTask(ctx, "s1", "second task", now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	loaded, _ = s.GetSandbox(ctx, "s1")
	if loaded.Task != "second task" || loaded.TaskHandedAt != nil {
		t.Fatalf("task after reset = %+v", loaded)
	}
	if err := s.SetSandboxTask(ctx, "ghost", "x", now); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("task on unknown sandbox = %v", err)
	}
	list, _ := s.ListSandboxes(ctx)
	if len(list) != 1 || list[0].Task != "second task" {
		t.Fatalf("list must carry the task column: %+v", list)
	}
	// Deleting the sandbox cascades its repo rows.
	if err := s.DeleteSandbox(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if sr, _ = s.SandboxRepos(ctx, "s1"); len(sr) != 0 {
		t.Fatalf("repo rows must cascade: %+v", sr)
	}
}
