package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
)

func TestImageLoadStreamsTheArchiveAndCollectsReferences(t *testing.T) {
	var received []byte
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/images/load", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-tar" || r.URL.Query().Get("quiet") != "0" {
			http.Error(w, "bad request shape", http.StatusBadRequest)
			return
		}
		received, _ = io.ReadAll(r.Body)
		enc := json.NewEncoder(w)
		_ = enc.Encode(map[string]string{"stream": "Loaded image: smith-runtime:ubuntu-26.04-v1\n"})
		_ = enc.Encode(map[string]string{"stream": "Loaded image ID: sha256:abc\n"})
	})
	c, err := New(fakeDaemon(t, mux))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	var seen []string
	refs, err := c.ImageLoad(context.Background(), strings.NewReader("tar-bytes"), func(l string) { seen = append(seen, l) })
	if err != nil {
		t.Fatal(err)
	}
	if string(received) != "tar-bytes" {
		t.Fatalf("daemon received %q", received)
	}
	if strings.Join(refs, ",") != "smith-runtime:ubuntu-26.04-v1,sha256:abc" {
		t.Fatalf("refs = %v", refs)
	}
	if len(seen) != 2 {
		t.Fatalf("progress lines = %v", seen)
	}
}

func TestImageLoadReportsDaemonErrorsAndEmptyLoads(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mode := "error"
	mux.HandleFunc("/v1.51/images/load", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		enc := json.NewEncoder(w)
		if mode == "error" {
			_ = enc.Encode(map[string]string{"error": "invalid tar header"})
			return
		}
		_ = enc.Encode(map[string]string{"stream": "nothing here\n"})
	})
	c, err := New(fakeDaemon(t, mux))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ImageLoad(context.Background(), strings.NewReader("x"), nil); ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "invalid tar header") {
		t.Fatalf("daemon error must surface: %v", err)
	}
	mode = "empty"
	if _, err := c.ImageLoad(context.Background(), strings.NewReader("x"), nil); err == nil {
		t.Fatal("a load that reports no image must fail")
	}
}

func TestImageSaveStreamsTheArchive(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/images/get", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query()["names"][0] != "smith-runtime:v1" {
			http.Error(w, "wrong name", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte("archive-bytes"))
	})
	c, err := New(fakeDaemon(t, mux))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	rc, err := c.ImageSave(context.Background(), []string{"smith-runtime:v1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	data, _ := io.ReadAll(rc)
	if string(data) != "archive-bytes" {
		t.Fatalf("got %q", data)
	}
	if _, err := c.ImageSave(context.Background(), nil); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("no refs: %v", err)
	}
}
