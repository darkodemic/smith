package docker

import "testing"

func TestRootAllowedOnlyForHelpersAndStaging(t *testing.T) {
	yes := [][]string{
		{"/usr/local/libexec/smith-volume-init"},
		{"/usr/local/libexec/smith-sandbox-helper", "seed"},
		{"/usr/local/libexec/smith-session-init", "agent", "stage", "--id", "primary"},
		{"/usr/local/libexec/smith-session-init", "agent", "unstage", "--id", "primary"},
		{"/usr/local/libexec/smith-session-init", "workspace", "init"},
		{"/usr/local/libexec/smith-session-init", "git-credential", "stage", "--gid", "1000"},
		{"/usr/local/libexec/smith-session-init", "git-credential", "unstage"},
		{"/usr/local/libexec/smith-session-init", "git-signing", "stage", "--gid", "1000"},
		{"/usr/local/libexec/smith-session-init", "git-signing", "unstage"},
	}
	no := [][]string{
		{"/usr/local/libexec/smith-session-init"},
		{"/usr/local/libexec/smith-session-init", "workspace"},
		{"/usr/local/libexec/smith-session-init", "workspace", "clone"},
		{"/usr/local/libexec/smith-session-init", "git-credential"},
		{"/usr/local/libexec/smith-session-init", "git-credential", "run"},
		{"/usr/local/libexec/smith-session-init", "git-signing"},
		{"/usr/local/libexec/smith-session-init", "git-signing", "run"},
		{"/usr/local/libexec/smith-session-init", "agent", "start", "--", "/bin/sh"},
		{"/usr/local/libexec/smith-session-init", "agent", "launch", "--id", "primary"},
		{"/usr/local/libexec/smith-session-init", "agent"},
		{"/bin/sh", "-c", "id"},
		{"/usr/local/libexec/smith-fake-agent", "run"},
	}
	for _, argv := range yes {
		if !rootAllowed(argv) {
			t.Errorf("%v must be allowed as root", argv)
		}
	}
	for _, argv := range no {
		if rootAllowed(argv) {
			t.Errorf("%v must not run as root", argv)
		}
	}
}
