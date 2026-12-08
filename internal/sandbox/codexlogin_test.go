package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/agent"
	fakeagent "github.com/darkodemic/smith/internal/agent/fake"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
)

// codexFake takes a credential document as one file, like the Codex
// adapter does with a ChatGPT login.
type codexFake struct{ authFake }

func (codexFake) Name() string { return "fakecodex" }

func (codexFake) CredentialFile(spec agent.Spec) string { return spec.Home + "/.fakecodex/auth.json" }

var _ agent.CredentialFileConsumer = codexFake{}

func codexLoginDoc(t *testing.T) []byte {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	jwt := func(payload map[string]any) string {
		b, _ := json.Marshal(payload)
		return enc([]byte(`{"alg":"RS256"}`)) + "." + enc(b) + "." + enc([]byte("sig"))
	}
	access := jwt(map[string]any{"exp": 4102444800, "https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-1", "chatgpt_plan_type": "team"}, "https://api.openai.com/profile": map[string]any{"email": "alice@example.com"}})
	doc := map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "tokens": map[string]any{"id_token": jwt(map[string]any{"exp": 4102444800}), "access_token": access, "refresh_token": "rt.1.CODEX-REFRESH", "account_id": "acct-1"}, "last_refresh": "2026-11-16T15:02:18Z"}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A Codex login reaches the sandbox as the one file the adapter names,
// byte for byte and private, and nothing of it enters the launch
// environment; an agent that takes no such file refuses the profile.
func TestCodexLoginLaunchWritesTheAuthFile(t *testing.T) {
	h := newLoginHarness(t)
	h.svc.adapters["fakecodex"] = codexFake{authFake{fakeagent.New()}}
	fs := h.fs
	ctx := context.Background()
	doc := codexLoginDoc(t)
	if _, err := h.auth.Add(ctx, auth.AddRequest{Alias: "chatgpt", Kind: auth.TypeCodexSubscription, Secret: doc}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.projects.Add(ctx, "company-product", "chatgpt"); err != nil && ops.CategoryOf(err) != ops.CategoryConflict {
		t.Fatal(err)
	}
	if _, err := h.projects.Allow(ctx, "company-product", "fakecodex", "chatgpt", true); err != nil {
		t.Fatal(err)
	}
	info, err := h.svc.Create(h.ctx, h.oc(), CreateRequest{Name: "demo", Adapter: "fakecodex", Project: "company-product"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Start(h.ctx, h.oc(), "demo", StartOptions{}); err != nil {
		t.Fatalf("start: %v", err)
	}
	rt := h.runtimeOf(info.Sandbox.ID)
	got, ok := fs.get(rt, "/home/dev/.fakecodex/auth.json")
	if !ok || got != string(doc) {
		t.Fatalf("auth.json = %q (present %v)", got, ok)
	}
	if mode, _ := fs.get(rt, "/home/dev/.fakecodex/auth.json mode"); mode != "private" {
		t.Fatalf("auth.json written %s", mode)
	}
	// The fake adapter copies every secret into FAKE_AUTH_TOKEN by design;
	// that the Codex adapter sets nothing for a login is its own unit test.
	if _, ok := h.stagedEnv()["FAKE_AUTH_KIND"]; !ok {
		t.Fatal("no staged launch environment")
	}
	// An agent without the file capability cannot take the profile.
	if _, err := h.projects.Allow(ctx, "company-product", "fakeauth", "chatgpt", true); err != nil {
		t.Fatal(err)
	}
	h.createAuth("plain", "company-product")
	if _, err := h.svc.Start(h.ctx, h.oc(), "plain", StartOptions{}); ops.CodeOf(err) != auth.CodeProviderUnsupp || !strings.Contains(err.Error(), "Codex login") {
		t.Fatalf("start without the capability = %v", err)
	}
}
