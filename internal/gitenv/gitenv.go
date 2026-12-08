// Package gitenv builds the environment for git child processes.
//
// Git exports GIT_DIR, GIT_INDEX_FILE and friends to the hooks it runs (from
// a worktree the paths are absolute), and every git invocation that inherits
// such an environment operates on that repository whatever its working
// directory is. A test suite or a command run from a hook would then write
// into the developer's repository instead of its own scratch repository
// (T-0032). Clean removes the variables that relocate a repository so that
// git discovers it from the working directory, as it does outside hooks.
package gitenv

import (
	"os"
	"strings"
)

// relocating lists the variables that point git at a repository, an index
// or an object store other than the one found from the working directory.
// GIT_CONFIG_* and GIT_TERMINAL_PROMPT are deliberately kept: they change
// behaviour, not the repository.
var relocating = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_PREFIX",
	"GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_NAMESPACE",
	"GIT_CEILING_DIRECTORIES",
	"GIT_DISCOVERY_ACROSS_FILESYSTEM",
}

// Clean returns environ without the variables that relocate a git
// repository. The input slice is not modified.
func Clean(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if relocates(kv) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// Environ is Clean(os.Environ()).
func Environ() []string { return Clean(os.Environ()) }

func relocates(kv string) bool {
	name, _, _ := strings.Cut(kv, "=")
	for _, r := range relocating {
		if name == r {
			return true
		}
	}
	return false
}
