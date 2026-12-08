// Package credpaths is the one list of home-relative locations that hold
// credentials, keys or shell history and therefore never cross a trust
// boundary: not from the operator's home into a setup revision, not from a
// bound folder into a sandbox, not out of a sandbox in an export. The four
// places that used to carry their own copy of this list had drifted apart;
// a path missing from one of them was a credential leaving the host.
package credpaths

import (
	"path"
	"strings"
)

// UnderHome are paths relative to a home directory. A directory entry
// covers everything below it.
var UnderHome = []string{
	".ssh", ".gnupg", ".aws", ".kube", ".docker", ".azure", ".password-store",
	".local/share/keyrings", ".config/gcloud", ".config/gh", ".config/smith",
	".config/op", ".config/git/credentials", ".config/git/credentials.d",
	".netrc", ".git-credentials", ".npmrc", ".pypirc", ".terraform.d/credentials.tfrc.json",
	".claude.json", ".claude/.credentials.json", ".codex/auth.json",
	".bash_history", ".zsh_history", ".python_history", ".node_repl_history", ".psql_history", ".mysql_history",
}

// Basenames are file names that mean a credential wherever they appear.
var Basenames = []string{
	".credentials.json", ".netrc", ".git-credentials", ".npmrc", ".pypirc",
	"id_rsa", "id_ecdsa", "id_ed25519", "id_dsa", "auth.json", ".claude.json",
}

// Forbidden reports whether rel, a clean slash-separated path relative to a
// home directory, is or lies under one of the credential locations, and
// which one.
func Forbidden(rel string) (string, bool) {
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")
	for _, f := range UnderHome {
		if rel == f || strings.HasPrefix(rel, f+"/") {
			return f, true
		}
	}
	base := path.Base(rel)
	for _, b := range Basenames {
		if base == b {
			return "**/" + b, true
		}
	}
	return "", false
}
