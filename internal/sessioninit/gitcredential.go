package sessioninit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/darkodemic/smith/internal/gitforge/credfile"
)

// Git credential staging (ADR-0015 Decision 2). smithd execs
// `smith-session-init git-credential stage --gid GID` as container root
// with the credential document on stdin, after the runtime is ready and
// before anything clones or the agent starts. The document lands on the
// /run tmpfs as root:GID 0640 through a temporary file and a rename, so the
// sandbox user can read it, nobody in the sandbox can replace it, and it
// disappears with the runtime. `unstage` removes it. A rotated token is
// the same exec with new content while the sandbox runs.

// DefaultGitCredentialDir is the staging directory in the image.
const DefaultGitCredentialDir = credfile.DefaultDir

// GitCredentialDir is the directory in use. Tests point it at a temporary
// directory; staging into the default root is a root-only operation.
var GitCredentialDir = DefaultGitCredentialDir

// GitCredentialFile is the staged document name.
const GitCredentialFile = credfile.FileName

func gitCredentialPath() string { return filepath.Join(GitCredentialDir, GitCredentialFile) }

// StageGitCredential validates the document on r and places it. An
// existing document is replaced atomically.
func StageGitCredential(gid int, r io.Reader) error {
	if os.Geteuid() != 0 && GitCredentialDir == DefaultGitCredentialDir {
		return errors.New("staging a git credential requires root: the stage directory must stay owned by root")
	}
	data, err := io.ReadAll(io.LimitReader(r, credfile.MaxBytes+1))
	if err != nil {
		return fmt.Errorf("read credential document: %w", err)
	}
	if len(data) > credfile.MaxBytes {
		return fmt.Errorf("credential document exceeds %d bytes", credfile.MaxBytes)
	}
	records, err := credfile.Parse(data)
	if err != nil {
		return err
	}
	if err := ensureStageDir(GitCredentialDir, gid, "credential dir"); err != nil {
		return err
	}
	return placeStagedFile(GitCredentialDir, GitCredentialFile, gid, credfile.Format(records), "credential document")
}

// UnstageGitCredential removes the staged document. A missing document is
// not an error.
func UnstageGitCredential() error {
	target := gitCredentialPath()
	if err := refuseSymlink(target); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RunGitCredentialCommand implements "git-credential stage|unstage".
func RunGitCredentialCommand(args []string, stdin io.Reader, stderr io.Writer) int {
	return runStageCommand("git-credential", args, stdin, stderr, StageGitCredential, UnstageGitCredential)
}
