package sandbox

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
)

func (h *harness) registerProject(name string, d store.ProjectDefaults) {
	h.t.Helper()
	now := time.Now()
	if err := h.st.CreateProject(h.ctx, &store.Project{ID: "id-" + name, Name: name, PolicyRevision: 1, Defaults: d, CreatedAt: now, UpdatedAt: now}); err != nil {
		h.t.Fatal(err)
	}
}

func policyOf(t *testing.T, info *SandboxInfo) Policy {
	t.Helper()
	var p Policy
	if err := json.Unmarshal(info.Sandbox.Policy, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestNamelessCreateTakesTheLowestFreeNumber covers ADR-0018 D3: the first
// nameless create of a project is <project>-1, the next one -2, a purged
// number is reused, and an unregistered label names sandboxes the same way.
func TestNamelessCreateTakesTheLowestFreeNumber(t *testing.T) {
	h := newHarness(t)
	h.registerProject("my-project", store.ProjectDefaults{Agent: "fake"})
	names := []string{}
	for range 3 {
		info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "my-project"})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, info.Sandbox.Name)
	}
	if strings.Join(names, " ") != "my-project-1 my-project-2 my-project-3" {
		t.Fatalf("names = %v", names)
	}
	if _, err := h.svc.Destroy(h.ctx, h.oc(), "my-project-2", DestroyOptions{Purge: true}); err != nil {
		t.Fatal(err)
	}
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "my-project"})
	if err != nil || info.Sandbox.Name != "my-project-2" {
		t.Fatalf("gap not reused: %+v %v", info, err)
	}
	// An explicit name that looks like a numbered one occupies the number.
	h.create("label-1")
	info, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "label", Adapter: "fake"})
	if err != nil || info.Sandbox.Name != "label-2" || info.Sandbox.ProjectID != "" {
		t.Fatalf("label project = %+v %v", info, err)
	}
	// An explicit name is still refused when taken, and the list carries the
	// project of each row.
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "my-project-1", Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatalf("taken name = %v", err)
	}
	rows, err := h.svc.List(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	projects := map[string]string{}
	for _, r := range rows {
		projects[r.Name] = r.Project
	}
	if projects["my-project-3"] != "my-project" || projects["label-2"] != "label" {
		t.Fatalf("list projects = %v", projects)
	}
}

func TestNamelessCreateNeedsAProject(t *testing.T) {
	h := newHarness(t)
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Adapter: "fake"}); ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(err.Error(), "name or a project") {
		t.Fatalf("no name, no project = %v", err)
	}
	if _, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Adapter: "fake", Project: "Bad_Name"}); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("invalid project label = %v", err)
	}
}

// TestConcurrentNamelessCreatesGetDistinctNames runs creates in parallel;
// under -race it also proves nameMu guards the choice.
func TestConcurrentNamelessCreatesGetDistinctNames(t *testing.T) {
	h := newHarness(t)
	h.registerProject("p", store.ProjectDefaults{Agent: "fake"})
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := []string{}
	errs := []error{}
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "p"})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			got = append(got, info.Sandbox.Name)
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	sort.Strings(got)
	want := []string{}
	for i := 1; i <= n; i++ {
		want = append(want, fmt.Sprintf("p-%d", i))
	}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v, want %v", got, want)
	}
}

// TestProjectDefaultsPrecedence covers ADR-0018 D2: flag > project >
// configuration, and the model follows the project's agent only.
func TestProjectDefaultsPrecedence(t *testing.T) {
	h := newHarness(t)
	h.cfg.SandboxDefaults.AgentModel = map[string]string{"fake": "config-model"}
	h.registerProject("proj", store.ProjectDefaults{Agent: "fake", Model: "project-model", MemoryMax: int64(512 * config.MiB), Egress: "allowlist"})
	h.registerProject("bare", store.ProjectDefaults{})

	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "proj"})
	if err != nil {
		t.Fatal(err)
	}
	p := policyOf(t, info)
	if p.Model != "project-model" || p.Limits.MemoryMax != int64(512*config.MiB) {
		t.Fatalf("project defaults not applied: model %q memory %d", p.Model, p.Limits.MemoryMax)
	}
	info, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "proj", Model: "flag-model", MemoryMax: 256 * config.MiB})
	if err != nil {
		t.Fatal(err)
	}
	if p := policyOf(t, info); p.Model != "flag-model" || p.Limits.MemoryMax != int64(256*config.MiB) {
		t.Fatalf("flags must win: model %q memory %d", p.Model, p.Limits.MemoryMax)
	}
	// No project default: the configuration applies.
	info, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "bare", Adapter: "fake"})
	if err != nil {
		t.Fatal(err)
	}
	if p := policyOf(t, info); p.Model != "config-model" {
		t.Fatalf("config default = %q", p.Model)
	}
	// A project without a default agent and a request without one: the
	// error names both ways out.
	_, err = h.svc.Create(h.ctx, h.oc(), CreateRequest{Project: "bare"})
	if ops.CategoryOf(err) != ops.CategoryInvalidInput || !strings.Contains(ops.Coerce(err).Remediation, "smith project set bare --agent") {
		t.Fatalf("missing agent = %v", err)
	}
}

func TestApplyProjectDefaultsKeepsModelWithItsAgentAndSetupWithAny(t *testing.T) {
	d := store.ProjectDefaults{Agent: "claude", Model: "claude-opus-5", Setup: "work", Egress: "public", MemoryMax: 1 << 30}
	got := ApplyProjectDefaults(CreateRequest{Adapter: "codex"}, d)
	if got.Model != "" || got.Setup != "work" || got.Egress != "public" || got.MemoryMax != 1<<30 {
		t.Fatalf("other agent inherited the claude model, or lost the setup that follows no agent: %+v", got)
	}
	got = ApplyProjectDefaults(CreateRequest{}, d)
	if got.Adapter != "claude" || got.Model != "claude-opus-5" || got.Setup != "work" {
		t.Fatalf("defaults = %+v", got)
	}
	got = ApplyProjectDefaults(CreateRequest{Adapter: "fake"}, store.ProjectDefaults{Model: "m"})
	if got.Model != "m" {
		t.Fatalf("a project without a default agent applies its model to any agent: %+v", got)
	}
}
