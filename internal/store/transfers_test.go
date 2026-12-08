package store

import (
	"context"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

func TestSandboxTransfersAreListedNewestFirstAndPurgedWithTheSandbox(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	if err := s.CreateSandbox(ctx, sampleSandbox("s1", "demo")); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	rows := []*SandboxTransfer{
		{ID: "t1", SandboxID: "s1", Direction: "put", RemotePath: "/workspace/api/.env", LocalName: ".env", Bytes: 42, SHA256: "aa", Transport: "ssh", CreatedAt: base},
		{ID: "t2", SandboxID: "s1", Direction: "get", RemotePath: "/workspace/build/report.html", LocalName: "report.html", Bytes: 1000, SHA256: "bb", Transport: "ssh", CreatedAt: base.Add(time.Minute)},
		{ID: "t3", SandboxID: "s1", Direction: "put", RemotePath: "/home/dev/.npmrc", LocalName: ".npmrc", Bytes: 0, SHA256: "cc", Transport: "ssh", CreatedAt: base.Add(2 * time.Minute)},
	}
	if err := s.InsertSandboxTransfers(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSandboxTransfers(ctx, nil); err != nil {
		t.Fatalf("empty batch must be a no-op, got %v", err)
	}
	got, err := s.ListSandboxTransfers(ctx, "s1", 0)
	if err != nil || len(got) != 3 || got[0].ID != "t3" || got[2].ID != "t1" {
		t.Fatalf("ListSandboxTransfers = %+v, %v", got, err)
	}
	if got[1].RemotePath != "/workspace/build/report.html" || got[1].Bytes != 1000 || got[1].LocalName != "report.html" || !got[1].CreatedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("row = %+v", got[1])
	}
	limited, err := s.ListSandboxTransfers(ctx, "s1", 2)
	if err != nil || len(limited) != 2 || limited[0].ID != "t3" || limited[1].ID != "t2" {
		t.Fatalf("limited = %+v, %v", limited, err)
	}
	// A batch is all or nothing: the constraint failure on the second row
	// leaves the first one out as well.
	bad := []*SandboxTransfer{
		{ID: "t4", SandboxID: "s1", Direction: "put", RemotePath: "/workspace/a", LocalName: "a", Bytes: 1, SHA256: "dd", Transport: "ssh", CreatedAt: base},
		{ID: "t5", SandboxID: "s1", Direction: "sideways", RemotePath: "/workspace/b", LocalName: "b", Bytes: 1, SHA256: "ee", Transport: "ssh", CreatedAt: base},
	}
	if err := s.InsertSandboxTransfers(ctx, bad); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("bad direction must be a constraint conflict, got %v", err)
	}
	if got, _ := s.ListSandboxTransfers(ctx, "s1", 0); len(got) != 3 {
		t.Fatalf("partial batch recorded: %+v", got)
	}
	// Unknown sandbox: the foreign key refuses.
	if err := s.InsertSandboxTransfers(ctx, []*SandboxTransfer{{ID: "t6", SandboxID: "ghost", Direction: "get", RemotePath: "/workspace/x", LocalName: "x", SHA256: "ff", Transport: "ssh", CreatedAt: base}}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("unknown sandbox must be refused, got %v", err)
	}
	// Purge: deleting the sandbox cascades to its transfers.
	if err := s.DeleteSandbox(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListSandboxTransfers(ctx, "s1", 0); err != nil || len(got) != 0 {
		t.Fatalf("transfers must go with the sandbox: %+v %v", got, err)
	}
	var n int
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sandbox_transfers`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows left = %d %v", n, err)
	}
}
