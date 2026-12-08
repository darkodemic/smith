package sessioninit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/gitsign/keydoc"
)

// Commit signing key staging (ADR-0035 D3). smithd execs
// `smith-session-init git-signing stage --gid GID` as container root with
// the key document on stdin, right after the git credential. Every key
// lands as signing/HOST.key below the credential directory on the /run
// tmpfs, root:GID 0640 like the token: the sandbox user can read it, nobody
// in the sandbox can replace it, and it disappears with the runtime. The
// git configuration that signs with the key, signing/HOST.gitconfig, is
// written after it and removed before it, so git never reads a
// configuration whose key is not there. The document is the whole set:
// what it does not name is removed. `unstage` removes the directory.
//
// OpenSSH refuses a private key with group bits only when the file belongs
// to the user loading it, so a root-owned file read through the group is
// accepted by `ssh-keygen -Y sign`, which is what git runs.

func gitSigningDir() string { return filepath.Join(GitCredentialDir, keydoc.DirName) }

// StageGitSigning validates the document on r and places its keys.
func StageGitSigning(gid int, r io.Reader) error {
	if os.Geteuid() != 0 && GitCredentialDir == DefaultGitCredentialDir {
		return errors.New("staging a signing key requires root: the stage directory must stay owned by root")
	}
	data, err := io.ReadAll(io.LimitReader(r, keydoc.MaxBytes+1))
	if err != nil {
		return fmt.Errorf("read signing key document: %w", err)
	}
	keys, err := keydoc.Parse(data)
	if err != nil {
		return err
	}
	if err := ensureStageDir(GitCredentialDir, gid, "credential dir"); err != nil {
		return err
	}
	dir := gitSigningDir()
	if err := ensureStageDir(dir, gid, "signing key dir"); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, k := range keys {
		want[keydoc.FileName(k.Host)], want[keydoc.ConfigFileName(k.Host)] = true, true
	}
	// What the document does not name goes first, so that a host that lost
	// its key stops signing even when a later step fails.
	if err := removeStagedSigning(dir, want); err != nil {
		return err
	}
	for _, k := range keys {
		if err := placeStagedFile(dir, keydoc.FileName(k.Host), gid, []byte(k.PrivateKey), "signing key"); err != nil {
			return err
		}
		if err := placeStagedFile(dir, keydoc.ConfigFileName(k.Host), gid, keydoc.GitConfig(k.Host), "signing configuration"); err != nil {
			return err
		}
	}
	return nil
}

// removeStagedSigning removes every entry of dir that keep does not name,
// the git configurations before the keys they point at.
func removeStagedSigning(dir string, keep map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read signing key dir: %w", err)
	}
	for _, configs := range []bool{true, false} {
		for _, e := range entries {
			if keep[e.Name()] || strings.HasSuffix(e.Name(), keydoc.ConfigSuffix) != configs {
				continue
			}
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("remove stale signing key: %w", err)
			}
		}
	}
	return nil
}

// UnstageGitSigning removes every staged key and its configuration. A
// missing directory is not an error.
func UnstageGitSigning() error {
	dir := gitSigningDir()
	if err := refuseSymlink(dir); err != nil {
		return err
	}
	if err := removeStagedSigning(dir, nil); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// ensureStageDir makes dir a root:gid 0750 directory that is not a symbolic
// link: traversable by the sandbox group only, so what it holds is not even
// listable by a process outside that group.
func ensureStageDir(dir string, gid int, what string) error {
	if err := refuseSymlink(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create %s: %w", what, err)
	}
	if err := refuseSymlink(dir); err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(dir, 0, gid); err != nil {
			return fmt.Errorf("chown %s: %w", what, err)
		}
		if err := os.Chmod(dir, 0o750); err != nil {
			return fmt.Errorf("chmod %s: %w", what, err)
		}
	}
	return nil
}

// placeStagedFile writes data as dir/name, root:gid 0640, through a
// temporary file and a rename, so a reader sees the old content or the new.
func placeStagedFile(dir, name string, gid int, data []byte, what string) error {
	target := filepath.Join(dir, name)
	if err := refuseSymlink(target); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+name+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(tmp, 0, gid); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("chown %s: %w", what, err)
		}
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// RunGitSigningCommand implements "git-signing stage|unstage".
func RunGitSigningCommand(args []string, stdin io.Reader, stderr io.Writer) int {
	return runStageCommand("git-signing", args, stdin, stderr, StageGitSigning, UnstageGitSigning)
}

// runStageCommand parses "stage [--gid GID] | unstage" for a staging
// subcommand and runs it.
func runStageCommand(name string, args []string, stdin io.Reader, stderr io.Writer, stage func(int, io.Reader) error, unstage func() error) int {
	prefix := "smith-session-init " + name
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: "+prefix+" stage [--gid GID] | unstage")
		return 2
	}
	gid := DefaultGID
	rest := args[1:]
	for len(rest) > 0 {
		if rest[0] != "--gid" {
			fmt.Fprintf(stderr, "%s: unknown argument %q\n", prefix, rest[0])
			return 2
		}
		if len(rest) < 2 {
			fmt.Fprintln(stderr, prefix+": --gid needs a value")
			return 2
		}
		n, err := strconv.Atoi(rest[1])
		if err != nil || n < 0 {
			fmt.Fprintln(stderr, prefix+": --gid must be a non-negative integer")
			return 2
		}
		gid = n
		rest = rest[2:]
	}
	var err error
	switch args[0] {
	case "stage":
		err = stage(gid, stdin)
	case "unstage":
		err = unstage()
	default:
		err = fmt.Errorf("unknown %s subcommand %q", name, args[0])
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	return 0
}
