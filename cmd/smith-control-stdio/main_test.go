package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					_, _ = c.Write([]byte("echo:" + line))
				}
			}()
		}
	}()
	return path
}

func writeConfig(t *testing.T, cfg Config) string {
	t.Helper()
	data, _ := json.Marshal(cfg)
	path := filepath.Join(t.TempDir(), "relay.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRelayRoundTrip(t *testing.T) {
	sock := startEchoServer(t)
	cfgPath := writeConfig(t, Config{RequestLiteral: "smith-rpc", ControlSocket: sock, MaxLineBytes: 4096, IdleTimeoutSeconds: 5})
	var out, errOut bytes.Buffer
	in := strings.NewReader(`{"id":"1","method":"ping"}` + "\n" + `{"id":"2"}` + "\n")
	code := run(cfgPath, "smith-rpc", in, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if out.String() != "echo:{\"id\":\"1\",\"method\":\"ping\"}\necho:{\"id\":\"2\"}\n" {
		t.Fatalf("out = %q", out.String())
	}
}

func TestLiteralMismatchIsRefused(t *testing.T) {
	sock := startEchoServer(t)
	cfgPath := writeConfig(t, Config{RequestLiteral: "smith-rpc", ControlSocket: sock, MaxLineBytes: 4096, IdleTimeoutSeconds: 5})
	var out, errOut bytes.Buffer
	for _, bad := range []string{"", "bash", "smith-rpc; id", "smith-rpc extra"} {
		if code := run(cfgPath, bad, strings.NewReader("x\n"), &out, &errOut); code != 1 || out.Len() != 0 {
			t.Fatalf("original %q: exit %d out %q", bad, code, out.String())
		}
	}
}

func TestOversizedLineAborts(t *testing.T) {
	sock := startEchoServer(t)
	cfgPath := writeConfig(t, Config{RequestLiteral: "smith-rpc", ControlSocket: sock, MaxLineBytes: 64, IdleTimeoutSeconds: 5})
	var out, errOut bytes.Buffer
	in := strings.NewReader(strings.Repeat("a", 100) + "\n")
	code := run(cfgPath, "smith-rpc", in, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "exceeds") {
		t.Fatalf("exit %d err %q", code, errOut.String())
	}
}

func TestUnreachableDaemonAndBadConfig(t *testing.T) {
	cfgPath := writeConfig(t, Config{RequestLiteral: "smith-rpc", ControlSocket: filepath.Join(t.TempDir(), "missing.sock"), MaxLineBytes: 4096, IdleTimeoutSeconds: 5})
	var out, errOut bytes.Buffer
	if code := run(cfgPath, "smith-rpc", strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "not reachable") {
		t.Fatalf("exit %d err %q", code, errOut.String())
	}
	bad := writeConfig(t, Config{RequestLiteral: "", ControlSocket: "relative", MaxLineBytes: 0})
	if code := run(bad, "smith-rpc", strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("bad config exit %d", code)
	}
	if code := run(filepath.Join(t.TempDir(), "nope.json"), "smith-rpc", strings.NewReader(""), &out, &errOut); code != 1 {
		t.Fatalf("missing explicit config exit %d", code)
	}
	_ = time.Second
}
