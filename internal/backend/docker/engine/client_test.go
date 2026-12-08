package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/ops"
)

// fakeDaemon serves a handler over a Unix socket in a temp dir.
func fakeDaemon(t *testing.T, handler http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "smith-engine-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "unix://" + path
}

func versionHandler(api string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Version{Version: "29.7.2", APIVersion: api, MinAPIVersion: "1.40", Os: "linux"})
	}
}

func TestNewRefusesNonUnixEndpoints(t *testing.T) {
	for _, ep := range []string{"tcp://127.0.0.1:2375", "http://x", "unix://relative/path", ""} {
		if _, err := New(ep); err == nil {
			t.Errorf("New(%q) should fail", ep)
		}
	}
	if _, err := New("unix:///run/user/1000/docker.sock"); err != nil {
		t.Fatalf("New(unix) error: %v", err)
	}
}

func TestNegotiatePicksMinOfServerAndSupported(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.55"))
	c, err := New(fakeDaemon(t, mux))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.APIVersion() != MaxSupportedAPIVersion {
		t.Fatalf("negotiated %s, want %s", c.APIVersion(), MaxSupportedAPIVersion)
	}
}

func TestNegotiateUsesOlderServerVersion(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.45"))
	c, _ := New(fakeDaemon(t, mux))
	if _, err := c.Negotiate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.APIVersion() != "1.45" {
		t.Fatalf("negotiated %s, want 1.45", c.APIVersion())
	}
}

func TestNegotiateRejectsTooOldDaemon(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.41"))
	c, _ := New(fakeDaemon(t, mux))
	_, err := c.Negotiate(context.Background())
	if ops.CategoryOf(err) != ops.CategoryUnsupported {
		t.Fatalf("err = %v, want unsupported", err)
	}
}

func TestVersionedPathsAndErrorMapping(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/containers/missing/json", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No such container: missing"}`))
	})
	mux.HandleFunc("/v1.51/containers/create", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"name in use"}`))
	})
	mux.HandleFunc("/v1.51/info", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	if _, err := c.Negotiate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := c.ContainerInspect(ctx, "missing")
	if !IsNotFound(err) || !strings.Contains(err.Error(), "No such container") {
		t.Fatalf("inspect err = %v", err)
	}
	_, err = c.ContainerCreate(ctx, "x", ContainerCreateRequest{Image: "i"})
	if !IsConflict(err) {
		t.Fatalf("create err = %v", err)
	}
	_, err = c.Info(ctx)
	if ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("info err = %v", err)
	}
}

func TestLabelFilterEncoding(t *testing.T) {
	var got string
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/volumes", func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("filters")
		_, _ = w.Write([]byte(`{"Volumes":[],"Warnings":null}`))
	})
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	_, _ = c.Negotiate(ctx)
	if _, err := c.VolumeList(ctx, map[string]string{"smith.session": "abc", "smith.role": ""}); err != nil {
		t.Fatal(err)
	}
	var f map[string][]string
	if err := json.Unmarshal([]byte(got), &f); err != nil {
		t.Fatalf("filters %q: %v", got, err)
	}
	labels := strings.Join(f["label"], ",")
	if !strings.Contains(labels, "smith.session=abc") || !strings.Contains(labels, "smith.role") {
		t.Fatalf("labels = %q", labels)
	}
}

func TestBuildStreamsAndSurfacesErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/build", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/x-tar" {
			t.Errorf("content type = %q", r.Header.Get("Content-Type"))
		}
		body, _ := io.ReadAll(r.Body)
		if !bytes.Contains(body, []byte("Dockerfile")) {
			t.Errorf("tar context missing Dockerfile entry")
		}
		if r.URL.Query().Get("t") == "fail:1" {
			_, _ = w.Write([]byte(`{"stream":"Step 1/1 : RUN false\n"}` + "\n" + `{"errorDetail":{"message":"exit code 1"},"error":"The command returned a non-zero code"}` + "\n"))
			return
		}
		_, _ = w.Write([]byte(`{"stream":"Step 1/1\n"}` + "\n" + `{"aux":{"ID":"sha256:abc"}}` + "\n" + `{"stream":"Successfully built abc\n"}` + "\n"))
	})
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	_, _ = c.Negotiate(ctx)
	tarCtx, err := TarFiles(map[string][]byte{"Dockerfile": []byte("FROM scratch\n")})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	id, err := c.Build(ctx, bytes.NewReader(tarCtx), "ok:1", nil, nil, func(s string) { lines = append(lines, s) })
	if err != nil || id != "sha256:abc" || len(lines) != 2 {
		t.Fatalf("Build = %q, %v, lines=%d", id, err, len(lines))
	}
	_, err = c.Build(ctx, bytes.NewReader(tarCtx), "fail:1", nil, nil, nil)
	if ops.CategoryOf(err) != ops.CategoryBackend || !strings.Contains(err.Error(), "exit code 1") {
		t.Fatalf("failed build err = %v", err)
	}
}

func frame(kind byte, payload string) []byte {
	hdr := make([]byte, frameHeader)
	hdr[0] = kind
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(payload)))
	return append(hdr, []byte(payload)...)
}

func TestDemuxAll(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(frameStdout, "hello "))
	buf.Write(frame(frameStderr, "warn"))
	buf.Write(frame(frameStdout, "world"))
	out, errOut, err := demuxAll(&buf)
	if err != nil || string(out) != "hello world" || string(errOut) != "warn" {
		t.Fatalf("demuxAll = %q, %q, %v", out, errOut, err)
	}
}

// hijackHandler upgrades the exec start request and streams frames.
func hijackHandler(t *testing.T, frames [][]byte, echoStdin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "tcp" {
			t.Errorf("missing Upgrade header")
		}
		// Drain the exec-start JSON body before hijacking so that only the
		// client's stdin bytes remain on the connection.
		_, _ = io.ReadAll(r.Body)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("server cannot hijack")
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\n")
		for _, f := range frames {
			_, _ = rw.Write(f)
		}
		_ = rw.Flush()
		if echoStdin {
			data, _ := io.ReadAll(rw.Reader)
			_, _ = conn.Write(frame(frameStdout, "echo:"+string(data)))
		}
	}
}

func TestExecRunCapturesOutputAndExitCode(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/containers/c1/exec", func(w http.ResponseWriter, r *http.Request) {
		var req ExecCreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.User != "dev" || len(req.Cmd) != 2 || !req.AttachStdout {
			t.Errorf("exec create request = %+v", req)
		}
		_, _ = w.Write([]byte(`{"Id":"e1"}`))
	})
	mux.HandleFunc("/v1.51/exec/e1/start", hijackHandler(t, [][]byte{frame(frameStdout, "out\n"), frame(frameStderr, "err\n")}, false))
	calls := 0
	mux.HandleFunc("/v1.51/exec/e1/json", func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"ID":"e1","Running":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ID":"e1","Running":false,"ExitCode":3}`))
	})
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	_, _ = c.Negotiate(ctx)
	res, err := c.ExecRun(ctx, "c1", ExecOptions{Cmd: []string{"id", "-u"}, User: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" {
		t.Fatalf("result = %+v", res)
	}
}

// TestExecRunEndsWithItsContext: a process that keeps its output open (an
// agent's FIFO where a config file belongs, a binary waiting on input) must
// not hold the call past ctx (T-0011). The fake daemon upgrades the
// connection and then never writes or closes it.
func TestExecRunEndsWithItsContext(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/containers/c1/exec", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"Id":"e9"}`))
	})
	mux.HandleFunc("/v1.51/exec/e9/start", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\n")
		_ = rw.Flush()
		<-release
	})
	mux.HandleFunc("/v1.51/exec/e9/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ID":"e9","Running":true}`))
	})
	c, _ := New(fakeDaemon(t, mux))
	_, _ = c.Negotiate(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.ExecRun(ctx, "c1", ExecOptions{Cmd: []string{"/bin/cat", "/home/dev/fifo"}})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("ExecRun returned after %s; the open stream held it", d)
	}
	if ops.CategoryOf(err) != ops.CategoryTimeout {
		t.Fatalf("error = %v (category %s), want a timeout", err, ops.CategoryOf(err))
	}
	// The same with stdin: its copy ends with the closed stream.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	start = time.Now()
	_, err = c.ExecRun(ctx2, "c1", ExecOptions{Cmd: []string{"/bin/sh"}, Stdin: strings.NewReader("read line\n")})
	if d := time.Since(start); d > 3*time.Second || ops.CategoryOf(err) != ops.CategoryTimeout {
		t.Fatalf("with stdin: returned after %s with %v", d, err)
	}
}

func TestExecStartStdinRoundTrip(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/exec/e2/start", hijackHandler(t, nil, true))
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	_, _ = c.Negotiate(ctx)
	conn, err := c.ExecStart(ctx, "e2", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != "echo:ping" {
		t.Fatalf("read = %q, %v", data, err)
	}
}

func TestExecStartMapsErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", versionHandler("1.51"))
	mux.HandleFunc("/v1.51/exec/e3/start", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"message":"container not running"}`))
	})
	c, _ := New(fakeDaemon(t, mux))
	ctx := context.Background()
	_, _ = c.Negotiate(ctx)
	_, err := c.ExecStart(ctx, "e3", false)
	if !IsConflict(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestTarDirectoryIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("b.txt", filepath.Join(dir, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	a, err := TarDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := TarDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("tar output differs between runs")
	}
	names := tarNames(t, a)
	want := "Dockerfile,sub/,sub/b.txt,sub/link"
	if names != want {
		t.Fatalf("entries = %s, want %s", names, want)
	}
	if _, err := TarDirectory(filepath.Join(dir, "Dockerfile")); ops.CategoryOf(err) != ops.CategoryInvalidInput {
		t.Fatalf("file as context: %v", err)
	}
}

func tarNames(t *testing.T, data []byte) string {
	t.Helper()
	tr := bufio.NewReader(bytes.NewReader(data))
	var names []string
	rd := newTarReader(tr)
	for {
		hdr, err := rd.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, hdr.Name)
	}
	return strings.Join(names, ",")
}
