package main

import (
	"bytes"
	"strings"
	"testing"
)

const sess = "11111111-1111-4111-8111-111111111111"

func TestParseFlags(t *testing.T) {
	good := []string{"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///run/user/1000/docker.sock", "--expected-uid", "1000", "--container", "abc123"}
	o, err := parseFlags(good, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if o.maxConns != 32 || o.sandboxPort != 2222 || o.expectedUID != 1000 {
		t.Fatalf("defaults = %+v", o)
	}
	bad := map[string][]string{
		"non-loopback":   {"--sandbox", sess, "--listen", "0.0.0.0:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a"},
		"lan address":    {"--sandbox", sess, "--listen", "192.168.1.5:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a"},
		"bad sandbox":    {"--sandbox", "demo", "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a"},
		"tcp endpoint":   {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "tcp://1.2.3.4:2375", "--expected-uid", "1", "--container", "a"},
		"missing uid":    {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--container", "a"},
		"bad container":  {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a/../b"},
		"relative ready": {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a", "--ready-file", "ready.json"},
		"max conns":      {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a", "--max-conns", "0"},
		"positional":     {"--sandbox", sess, "--listen", "127.0.0.1:22101", "--docker-endpoint", "unix:///s", "--expected-uid", "1", "--container", "a", "extra"},
	}
	for name, args := range bad {
		if _, err := parseFlags(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	var errOut bytes.Buffer
	if code := run([]string{"--listen", "nope"}, &errOut, nil); code != 2 || !strings.Contains(errOut.String(), "smith-ingress:") {
		t.Fatalf("run with bad flags: exit %d, %q", code, errOut.String())
	}
}
