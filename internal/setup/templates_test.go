package setup

import (
	"testing"

	"github.com/darkodemic/smith/internal/network/egress"
)

// TestEgressAllowlistTemplateParses pins the template to the schema the proxy
// actually reads; a mismatch here means smith-egress can never start after
// setup.
func TestEgressAllowlistTemplateParses(t *testing.T) {
	text, err := renderTemplate("egress-allowlist.yaml", nil)
	if err != nil {
		t.Fatal(err)
	}
	al, err := egress.ParseAllowlist([]byte(text))
	if err != nil {
		t.Fatalf("template does not parse with the proxy's parser: %v", err)
	}
	for _, want := range []string{"api.anthropic.com", "github.com", "registry-1.docker.io", "herdr.dev"} {
		if _, ok := al.Allows(want, 443); !ok {
			t.Errorf("%s:443 must be allowed by the starting allowlist", want)
		}
	}
	if _, ok := al.Allows("example.com", 443); ok {
		t.Error("unlisted hosts must be denied")
	}
	if _, ok := al.Allows("api.anthropic.com", 22); ok {
		t.Error("unlisted ports must be denied")
	}
}
