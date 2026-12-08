package agentsetup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func newService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "registry.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewService(st, filepath.Join(dir, "setups"))
}

// revisionWith builds a valid revision whose single home file has content.
func revisionWith(name string, content []byte) Revision {
	return Revision{Contract: Contract, Setup: name, Home: []string{".agents"},
		Files: []FileEntry{{Path: "home/.agents/AGENTS.md", SHA256: HashBytes(content), Size: int64(len(content)), Mode: 0o644}}}
}

func TestPublishSendsOnlyMissingContentInPieces(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	content := bytes.Repeat([]byte("x"), 3*BlobBatchBytes/2)
	req := PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: revisionWith("personal", content)}
	begin, err := s.Begin(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	sum := HashBytes(content)
	if !begin.New || begin.Current || len(begin.Missing) != 1 || begin.Missing[0] != sum {
		t.Fatalf("begin = %+v", begin)
	}
	if _, err := s.Commit(ctx, req); ops.CategoryOf(err) != ops.CategoryPrecondition {
		t.Fatalf("commit before upload: %v", err)
	}
	half := len(content) / 2
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: sum, Size: int64(len(content)), Offset: 0, Data: content[:half]}}); err != nil {
		t.Fatal(err)
	}
	// A piece that does not continue where the daemon's copy ends.
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: sum, Size: int64(len(content)), Offset: 10, Data: content[10:20]}}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("gap: %v", err)
	}
	prog, err := s.PutBlobs([]BlobPiece{{SHA256: sum, Size: int64(len(content)), Offset: int64(half), Data: content[half:]}})
	if err != nil || !prog[0].Complete {
		t.Fatalf("second piece: %+v %v", prog, err)
	}
	res, err := s.Commit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || !res.Changed || res.Files != 1 || res.Bytes != int64(len(content)) {
		t.Fatalf("commit = %+v", res)
	}
	// The same revision again is current and needs nothing.
	again, err := s.Begin(ctx, req)
	if err != nil || !again.Current || len(again.Missing) != 0 || again.New {
		t.Fatalf("again = %+v %v", again, err)
	}
	stored, err := os.ReadFile(filepath.Join(s.BlobDir(), sum))
	if err != nil || !bytes.Equal(stored, content) {
		t.Fatalf("stored blob: %v", err)
	}
}

func TestPutBlobsRefusesWrongContentAndOversizedRequests(t *testing.T) {
	s := newService(t)
	sum := HashBytes([]byte("right"))
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: sum, Size: 5, Data: []byte("wrong")}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("wrong content: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.BlobDir(), sum)); err == nil {
		t.Fatal("a blob with the wrong content became visible")
	}
	big := make([]byte, BlobBatchBytes+1)
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes(big), Size: int64(len(big)), Data: big}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("oversized request: %v", err)
	}
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: "../x", Size: 1, Data: []byte("x")}}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("bad hash: %v", err)
	}
}

func publish(t *testing.T, s *Service, name string, content []byte) *CommitResult {
	t.Helper()
	ctx := context.Background()
	req := PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: revisionWith(name, content)}
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes(content), Size: int64(len(content)), Data: content}}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Commit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOnlyTheOwnerReplacesOrRemovesASetup(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	publish(t, s, "personal", []byte("v1"))
	other := PublishRequest{Owner: "uid=1001", Origin: "x", Mode: ModeSync, Revision: revisionWith("personal", []byte("v1"))}
	if _, err := s.Begin(ctx, other); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("other owner begin: %v", err)
	}
	if _, err := s.Remove(ctx, "uid=1001", "personal", false); ops.CategoryOf(err) != ops.CategoryUnauthorized {
		t.Fatalf("other owner remove: %v", err)
	}
}

func TestShowListDefaultAndRemoveSweepsUnusedContent(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	publish(t, s, "personal", []byte("v1"))
	second := publish(t, s, "personal", []byte("v2"))
	publish(t, s, "work", []byte("v2"))
	if !second.Changed || second.Previous == "" {
		t.Fatalf("second = %+v", second)
	}
	if _, err := s.SetDefault(ctx, "personal"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetDefault(ctx, "ghost"); ops.CategoryOf(err) != ops.CategoryNotFound {
		t.Fatalf("default ghost: %v", err)
	}
	views, err := s.List(ctx)
	if err != nil || len(views) != 2 || !views[0].Default || views[0].Revisions != 2 {
		t.Fatalf("list = %+v %v", views, err)
	}
	d, err := s.Show(ctx, "personal", true)
	if err != nil || len(d.History) != 2 || len(d.FileList) != 1 || d.Revision != second.RevisionID {
		t.Fatalf("show = %+v %v", d, err)
	}
	res, err := s.Remove(ctx, "uid=1000", "personal", false)
	if err != nil {
		t.Fatal(err)
	}
	// v1 is gone; v2 stays because setup work still uses it.
	if res.Revisions != 2 || res.BlobsRemoved != 1 {
		t.Fatalf("remove = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(s.BlobDir(), HashBytes([]byte("v2")))); err != nil {
		t.Fatal("content of another setup was removed")
	}
	if def, _ := s.Default(ctx); def != "" {
		t.Fatalf("default survived its setup: %s", def)
	}
}

func TestRemoveDropsSecretsAndReportsUnreadableRevisions(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	sec := secrets.NewMemory()
	s.SetSecretStore(sec)
	rev := revisionWith("personal", []byte("v1"))
	rev.Secrets = []string{"LINEAR_TOKEN"}
	req := PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: rev}
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes([]byte("v1")), Size: 2, Data: []byte("v1")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSecret(ctx, "uid=1000", "personal", "LINEAR_TOKEN", []byte("ghp-1")); err != nil {
		t.Fatal(err)
	}
	// Values that only older revisions declared, as if pushed before the
	// manifest dropped them.
	for _, v := range []string{"JIRA_TOKEN", "LOST_TOKEN"} {
		if _, err := sec.Import(ctx, SecretRef("personal", v), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	// One revision decodes only partly, the other not at all.
	at := time.Now().UTC()
	for _, r := range []*store.AgentSetupRevision{
		{ID: "partly", Setup: "personal", Manifest: `{"files":"not a list","secrets":["JIRA_TOKEN"]}`, CreatedAt: at},
		{ID: "corrupt", Setup: "personal", Manifest: `{"secrets":["LOST_TOKEN"`, CreatedAt: at},
	} {
		if err := s.store.PutAgentSetupRevision(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	res, err := s.Remove(ctx, "uid=1000", "personal", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Revisions != 3 || len(res.Unread) != 1 || res.Unread[0] != "corrupt" {
		t.Fatalf("remove = %+v", res)
	}
	for _, v := range []string{"LINEAR_TOKEN", "JIRA_TOKEN"} {
		if _, err := sec.Current(ctx, SecretRef("personal", v)); !errors.Is(err, secrets.ErrNotFound) {
			t.Fatalf("%s after the setup went: %v", v, err)
		}
	}
	// The value only the corrupt revision named stays, and the result
	// says so instead of hiding it.
	if gen, err := sec.Current(ctx, SecretRef("personal", "LOST_TOKEN")); err != nil || gen != 1 {
		t.Fatalf("LOST_TOKEN = %d %v", gen, err)
	}
}

// publishSecrets publishes revision i of setup personal declaring vars.
func publishSecrets(t *testing.T, s *Service, i int, vars ...string) {
	t.Helper()
	content := []byte{byte('a' + i)}
	rev := revisionWith("personal", content)
	rev.Secrets = vars
	if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes(content), Size: 1, Data: content}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(context.Background(), PublishRequest{Owner: "uid=1000", Origin: "laptop-1", Mode: ModeSync, Revision: rev}); err != nil {
		t.Fatal(err)
	}
	// Revisions are ordered by time; make it distinct.
	time.Sleep(2 * time.Millisecond)
}

func TestPruneDropsSecretsNoKeptRevisionDeclares(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	sec := secrets.NewMemory()
	s.SetSecretStore(sec)
	push := func(i int, vars ...string) { t.Helper(); publishSecrets(t, s, i, vars...) }
	isSet := func(v string) bool {
		_, err := sec.Current(ctx, SecretRef("personal", v))
		return err == nil
	}
	push(0, "JIRA_TOKEN", "SENTRY_TOKEN")
	for _, v := range []string{"JIRA_TOKEN", "SENTRY_TOKEN"} {
		if _, err := s.SetSecret(ctx, "uid=1000", "personal", v, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	// SENTRY_TOKEN leaves the manifest; the first revision still declares
	// it while it is among the newest KeepRevisions.
	for i := 1; i < KeepRevisions; i++ {
		push(i, "JIRA_TOKEN")
	}
	if !isSet("SENTRY_TOKEN") {
		t.Fatal("SENTRY_TOKEN went while a kept revision declared it")
	}
	push(KeepRevisions, "JIRA_TOKEN")
	if isSet("SENTRY_TOKEN") || !isSet("JIRA_TOKEN") {
		t.Fatalf("after pruning: SENTRY_TOKEN set %v, JIRA_TOKEN set %v", isSet("SENTRY_TOKEN"), isSet("JIRA_TOKEN"))
	}
	// Declared again, it starts without the old value.
	push(KeepRevisions+1, "JIRA_TOKEN", "SENTRY_TOKEN")
	list, err := s.Secrets(ctx, "personal")
	if err != nil || len(list) != 2 || !list[0].Set || list[1].Set {
		t.Fatalf("secrets = %+v %v", list, err)
	}
}

func TestPruneKeepsSecretsWhenAKeptRevisionIsUnreadable(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	sec := secrets.NewMemory()
	s.SetSecretStore(sec)
	publishSecrets(t, s, 0, "SENTRY_TOKEN")
	if _, err := s.SetSecret(ctx, "uid=1000", "personal", "SENTRY_TOKEN", []byte("v")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < KeepRevisions; i++ {
		publishSecrets(t, s, i)
	}
	// The newest revision cannot be read, so it might declare SENTRY_TOKEN.
	corrupt := &store.AgentSetupRevision{ID: "corrupt", Setup: "personal", Manifest: `{"secrets":[`, CreatedAt: time.Now().UTC()}
	if err := s.store.PutAgentSetupRevision(ctx, corrupt); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	n, err := s.pruneRevisions(ctx, "personal")
	s.mu.Unlock()
	if err != nil || n != 1 {
		t.Fatalf("prune = %d %v", n, err)
	}
	if _, err := sec.Current(ctx, SecretRef("personal", "SENTRY_TOKEN")); err != nil {
		t.Fatalf("SENTRY_TOKEN went although a kept revision could not be read: %v", err)
	}
}

func TestAnUnreadableRevisionStopsTheSweepAndIsReported(t *testing.T) {
	ctx := context.Background()
	s := newService(t)
	publish(t, s, "personal", []byte("v1"))
	publish(t, s, "work", []byte("w1"))
	blob := func(content string) string { return filepath.Join(s.BlobDir(), HashBytes([]byte(content))) }
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	orphan := func(content string) string {
		t.Helper()
		if _, err := s.PutBlobs([]BlobPiece{{SHA256: HashBytes([]byte(content)), Size: int64(len(content)), Data: []byte(content)}}); err != nil {
			t.Fatal(err)
		}
		return blob(content)
	}
	// Uploaded content no revision names goes with the next changing push.
	first := orphan("orphan-1")
	if res := publish(t, s, "personal", []byte("v2")); len(res.Unread) != 0 {
		t.Fatalf("push = %+v", res)
	}
	if exists(first) {
		t.Fatal("unreferenced content survived a push")
	}
	// A revision of another setup that no longer decodes.
	corrupt := &store.AgentSetupRevision{ID: "corrupt", Setup: "work", Manifest: `{"files":[`, CreatedAt: time.Now().UTC()}
	if err := s.store.PutAgentSetupRevision(ctx, corrupt); err != nil {
		t.Fatal(err)
	}
	second := orphan("orphan-2")
	stale := filepath.Join(s.BlobDir(), ".part-stale")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	want := []UnreadRevision{{Setup: "work", Revision: "corrupt"}}
	res := publish(t, s, "personal", []byte("v3"))
	if !reflect.DeepEqual(res.Unread, want) {
		t.Fatalf("push unread = %+v", res.Unread)
	}
	// Blobs stay, since what the unread revision uses is unknown; an
	// abandoned piece still goes, because no manifest names a piece.
	if !exists(second) {
		t.Fatal("content was removed although a revision could not be read")
	}
	if exists(stale) {
		t.Fatal("an abandoned piece survived the sweep")
	}
	rm, err := s.Remove(ctx, "uid=1000", "personal", false)
	if err != nil {
		t.Fatal(err)
	}
	if rm.Revisions != 3 || rm.BlobsRemoved != 0 || len(rm.Unread) != 0 || !reflect.DeepEqual(rm.UnreadElsewhere, want) {
		t.Fatalf("remove = %+v", rm)
	}
	for _, c := range []string{"v1", "v2", "v3", "orphan-2"} {
		if !exists(blob(c)) {
			t.Fatalf("%s was removed although a revision could not be read", c)
		}
	}
	// With the setup of the unread revision gone, the sweep catches up.
	rm, err = s.Remove(ctx, "uid=1000", "work", false)
	if err != nil {
		t.Fatal(err)
	}
	if rm.BlobsRemoved != 5 || len(rm.UnreadElsewhere) != 0 {
		t.Fatalf("remove work = %+v", rm)
	}
	if entries, _ := os.ReadDir(s.BlobDir()); len(entries) != 0 {
		t.Fatalf("blobs left: %d", len(entries))
	}
}
