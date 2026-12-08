package transfer

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// Quote renders a path for the sftp batch grammar: double quotes around the
// whole path, with embedded double quotes escaped. Everything else that the
// grammar treats specially is refused by CheckPathText rather than escaped,
// because sftp applies glob expansion to some commands and not to others and
// a backslash therefore means different things on different lines.
func Quote(p string) (string, error) {
	if err := CheckPathText(p); err != nil {
		return "", err
	}
	return `"` + strings.ReplaceAll(p, `"`, `\"`) + `"`, nil
}

// Unquote reverses Quote for a string that starts and ends with double
// quotes. It reads the echo of a command that sftp prints in batch mode.
func Unquote(s string) (string, bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return "", false
	}
	return strings.ReplaceAll(s[1:len(s)-1], `\"`, `"`), true
}

// Script is an sftp batch script. Every command that may legitimately fail
// without ending the transfer (a `mkdir` of a directory that exists, an
// `ls` of a directory that does not) is prefixed with `-`, which is how
// sftp -b is told to continue; everything else aborts the batch and fails
// the transfer, which is what a transfer wants.
type Script struct {
	lines []string
}

// Ls lists a remote directory in long numeric form, ignoring a failure so
// that a missing directory does not abort the preflight.
func (s *Script) Ls(dir string) error {
	q, err := Quote(dir)
	if err != nil {
		return err
	}
	s.lines = append(s.lines, "-ls -lan "+q)
	return nil
}

// Mkdir creates a remote directory; an existing directory is not an error.
func (s *Script) Mkdir(dir string) error {
	q, err := Quote(dir)
	if err != nil {
		return err
	}
	s.lines = append(s.lines, "-mkdir "+q)
	return nil
}

// Put uploads one local file to one remote path.
func (s *Script) Put(local, remote string) error {
	ql, err := Quote(local)
	if err != nil {
		return err
	}
	qr, err := Quote(remote)
	if err != nil {
		return err
	}
	s.lines = append(s.lines, "put "+ql+" "+qr)
	return nil
}

// Get downloads a remote path to a local path; with recursive it copies a
// directory tree (sftp skips symbolic links inside it).
func (s *Script) Get(remote, local string, recursive bool) error {
	qr, err := Quote(remote)
	if err != nil {
		return err
	}
	ql, err := Quote(local)
	if err != nil {
		return err
	}
	flag := ""
	if recursive {
		flag = "-R "
	}
	s.lines = append(s.lines, "get "+flag+qr+" "+ql)
	return nil
}

// Chmod sets the permission bits of a remote path.
func (s *Script) Chmod(mode os.FileMode, remote string) error {
	q, err := Quote(remote)
	if err != nil {
		return err
	}
	s.lines = append(s.lines, fmt.Sprintf("chmod %o %s", mode.Perm(), q))
	return nil
}

// Len returns the number of commands.
func (s *Script) Len() int { return len(s.lines) }

// String renders the script for sftp's stdin.
func (s *Script) String() string {
	if len(s.lines) == 0 {
		return ""
	}
	return strings.Join(s.lines, "\n") + "\n"
}

// Argv builds the sftp invocation for an alias from the managed ssh_config,
// reading the batch from stdin. The config carries identity, known_hosts and
// host key pinning exactly as it does for `smith ssh`; `-b` implies
// BatchMode, so nothing ever prompts.
func Argv(sftpPath, configFile, alias string) []string {
	return []string{sftpPath, "-F", configFile, "-b", "-", "--", alias}
}

// ParseMode reads an octal permission set for --mode. Only permission bits
// are accepted: setuid, setgid and sticky are never part of a transfer.
func ParseMode(s string) (os.FileMode, error) {
	t := strings.TrimPrefix(strings.TrimPrefix(s, "0o"), "0O")
	n, err := strconv.ParseUint(t, 8, 32)
	if err != nil || n > 0o777 {
		return 0, ops.New(ops.CategoryInvalidInput, "--mode must be an octal permission set such as 0600 or 755").
			WithRemediation("only permission bits are accepted; setuid, setgid and sticky bits are refused")
	}
	return os.FileMode(n), nil
}
