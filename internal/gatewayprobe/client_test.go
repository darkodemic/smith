package gatewayprobe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/ops"
)

// TestModelsAsksTheGatewayOnceWithTheKey: one GET of /v1/models with the
// key as a bearer token; a 2xx carries the ids, 401 and 403 come back as
// the status with no models, a redirect is refused, a gateway that does not
// answer in time is unreachable, and the key never reaches an error.
func TestModelsAsksTheGatewayOnceWithTheKey(t *testing.T) {
	var seen struct {
		path, query, auth, version string
	}
	status := 200
	body := `{"data": [{"id": "company-opus"}, {"id": "company-sonnet"}, {"id": ""}], "object": "list"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.path, seen.query, seen.auth, seen.version = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("anthropic-version")
		switch status {
		case 302:
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		case -1:
			time.Sleep(2 * Timeout)
		default:
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()
	c := NewWith(http.DefaultTransport, "smith/test", true)
	res, err := c.Models(context.Background(), srv.URL+"/", "FAKE-KEY")
	if err != nil || res.Status != 200 || strings.Join(res.Models, ",") != "company-opus,company-sonnet" {
		t.Fatalf("models = %+v %v", res, err)
	}
	if seen.path != "/v1/models" || seen.query != "limit=1000" || seen.auth != "Bearer FAKE-KEY" || seen.version == "" {
		t.Fatalf("request = %+v", seen)
	}
	// An openai-responses route names the version segment itself: the
	// probe does not double it.
	if _, err := c.Models(context.Background(), srv.URL+"/v1", "FAKE-KEY"); err != nil || seen.path != "/v1/models" {
		t.Fatalf("base URL with /v1: path %q %v", seen.path, err)
	}
	for _, code := range []int{401, 403, 500} {
		status = code
		res, err := c.Models(context.Background(), srv.URL, "FAKE-KEY")
		if err != nil || res.Status != code || len(res.Models) != 0 {
			t.Fatalf("status %d = %+v %v", code, res, err)
		}
	}
	status = 302
	if _, err := c.Models(context.Background(), srv.URL, "FAKE-KEY"); ops.CodeOf(err) != auth.CodeGatewayUnreachable || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect = %v", err)
	}
	status = 200
	body = "not json"
	if _, err := c.Models(context.Background(), srv.URL, "FAKE-KEY"); ops.CodeOf(err) != auth.CodeGatewayUnreachable {
		t.Fatalf("bad body = %v", err)
	}
	// A plain http gateway is refused unless loopback fixtures are allowed.
	if _, err := NewWith(http.DefaultTransport, "smith/test", false).Models(context.Background(), srv.URL, "FAKE-KEY"); ops.CodeOf(err) != auth.CodeEndpointNotAppr {
		t.Fatalf("insecure url = %v", err)
	}
	// A host that does not answer is unreachable, and the error names
	// neither the key nor a secret.
	if _, err := c.Models(context.Background(), "http://127.0.0.1:1", "FAKE-KEY"); ops.CodeOf(err) != auth.CodeGatewayUnreachable || strings.Contains(err.Error(), "FAKE-KEY") {
		t.Fatalf("closed port = %v", err)
	}
}

// TestModelsGivesUpAfterTheTimeout: the probe allows Timeout and no more,
// like Claude Code's own model discovery.
func TestModelsGivesUpAfterTheTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * Timeout):
		}
	}))
	defer srv.Close()
	c := NewWith(http.DefaultTransport, "smith/test", true)
	started := time.Now()
	_, err := c.Models(context.Background(), srv.URL, "FAKE-KEY")
	if ops.CodeOf(err) != auth.CodeGatewayUnreachable || time.Since(started) > Timeout+time.Second {
		t.Fatalf("timeout = %v after %s", err, time.Since(started))
	}
}
