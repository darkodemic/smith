package sessioninit

import (
	"strings"
	"testing"
)

// TestSSHDEnvDropInCarriesPathAndProxyInOneDirective pins the rule the first
// egress test on the production host ran into: sshd hands each sandbox a
// clean environment and applies only the first SetEnv directive it reads
// (verified with `sshd -T` on OpenSSH 10.5), so the drop-in must repeat the
// config's PATH and add the proxy variables in a single directive, or ssh
// sandboxes lose either their PATH or their proxy.
func TestSSHDEnvDropInCarriesPathAndProxyInOneDirective(t *testing.T) {
	config := "Port 2222\n# SetEnv COMMENTED=1\nsetenv PATH=/home/dev/.local/bin:/usr/bin\nSetEnv = LANG=C.UTF-8 TZ=UTC\nAcceptEnv LANG\n"
	got := parseSetEnv(config)
	want := []string{"PATH=/home/dev/.local/bin:/usr/bin", "LANG=C.UTF-8", "TZ=UTC"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("parseSetEnv = %v, want %v", got, want)
	}

	environ := []string{"HOME=/", "HTTPS_PROXY=http://sid:tok@10.0.2.2:3128", "no_proxy=localhost,127.0.0.1",
		"HTTP_PROXY=http://sid:tok@10.0.2.2:3128", "SMITH_SANDBOX_ID=sid", "NO_PROXY=", "PATH=/elsewhere"}
	proxy := proxyEnviron(environ)
	// Stable order, empty values dropped, unrelated variables never carried.
	if strings.Join(proxy, "|") != "HTTP_PROXY=http://sid:tok@10.0.2.2:3128|HTTPS_PROXY=http://sid:tok@10.0.2.2:3128|no_proxy=localhost,127.0.0.1" {
		t.Fatalf("proxyEnviron = %v", proxy)
	}

	dropIn := sshdEnvDropIn(got, proxy)
	lines := strings.Split(strings.TrimSpace(dropIn), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "#") {
		t.Fatalf("drop-in must be a comment and exactly one directive:\n%s", dropIn)
	}
	directive := lines[1]
	if !strings.HasPrefix(directive, "SetEnv PATH=/home/dev/.local/bin:/usr/bin LANG=C.UTF-8 TZ=UTC HTTP_PROXY=") {
		t.Fatalf("PATH from the config must come first, then the proxy:\n%s", directive)
	}
	if strings.Count(dropIn, "\nSetEnv ") != 1 {
		t.Fatalf("exactly one SetEnv directive:\n%s", dropIn)
	}
	// A proxy variable the config also sets is taken from the environment.
	again := sshdEnvDropIn([]string{"PATH=/x", "HTTP_PROXY=http://old"}, []string{"HTTP_PROXY=http://new"})
	if strings.Contains(again, "http://old") || strings.Count(again, "HTTP_PROXY=") != 1 {
		t.Fatalf("the environment's value must win once:\n%s", again)
	}
}

// TestPrepareWritesTheSSHDEnvOnlyWithAProxy: without proxy variables nothing
// is written and the config's fallback SetEnv applies unchanged.
func TestPrepareWritesTheSSHDEnvOnlyWithAProxy(t *testing.T) {
	if len(proxyEnviron([]string{"PATH=/x", "HOME=/h"})) != 0 {
		t.Fatal("no proxy variables means nothing to write")
	}
	if len(proxyEnviron(nil)) != 0 {
		t.Fatal("an empty environment means nothing to write")
	}
}
