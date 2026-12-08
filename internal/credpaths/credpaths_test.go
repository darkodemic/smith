package credpaths

import "testing"

func TestForbidden(t *testing.T) {
	for _, rel := range []string{".ssh/id_ed25519", ".ssh", ".config/gh/hosts.yml", ".kube/config", "project/.npmrc", "deep/dir/id_rsa", ".bash_history", ".claude/.credentials.json", "./.aws/credentials"} {
		if _, ok := Forbidden(rel); !ok {
			t.Errorf("%s must be forbidden", rel)
		}
	}
	for _, rel := range []string{".claude/skills/x/SKILL.md", "src/main.go", ".config/herdr/config.toml", "notes/.sshd", "auth.json.example", ".kubeconfig-notes"} {
		if f, ok := Forbidden(rel); ok {
			t.Errorf("%s must be allowed, matched %s", rel, f)
		}
	}
}
