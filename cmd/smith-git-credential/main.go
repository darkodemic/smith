// Command smith-git-credential is the git credential helper registered in
// the sandbox image's system gitconfig (ADR-0015 Decision 2). It answers
// `get` for exactly the hosts whose credential smithd staged under
// /run/smith-git and stays silent for every other host, so a token can never
// be sent anywhere but its own forge. `store` and `erase` are accepted and
// ignored: git must not cache the credential in the home volume, and a
// rotated token arrives through the staged file, not through git. The
// protocol is the one git-credential(1) documents: key=value lines on stdin
// up to a blank line, key=value lines on stdout.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/gitforge/credfile"
)

// maxInputBytes bounds what the helper reads from git.
const maxInputBytes = 1 << 20

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, credfile.DefaultPath, time.Now))
}

// query is what git told us about the credential it wants.
type query struct {
	protocol string
	host     string
	username string
	// authtype records whether git announced the authtype capability, the
	// only condition under which ephemeral may be sent back.
	authtype bool
}

// readQuery parses git's attribute lines up to the first blank line.
func readQuery(r io.Reader) (query, error) {
	var q query
	sc := bufio.NewScanner(io.LimitReader(r, maxInputBytes))
	sc.Buffer(make([]byte, 64<<10), 64<<10)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue // unrecognised attributes are discarded, as git does
		}
		switch key {
		case "protocol":
			q.protocol = value
		case "host":
			q.host = value
		case "username":
			q.username = value
		case "url":
			// git sends protocol and host itself; a url attribute comes
			// from callers of `git credential`. Take what we need from it.
			if scheme, rest, ok := strings.Cut(value, "://"); ok {
				q.protocol = scheme
				hostPart := rest
				if i := strings.IndexByte(hostPart, '/'); i >= 0 {
					hostPart = hostPart[:i]
				}
				if i := strings.LastIndexByte(hostPart, '@'); i >= 0 {
					q.username, hostPart = hostPart[:i], hostPart[i+1:]
					if j := strings.IndexByte(q.username, ':'); j >= 0 {
						q.username = q.username[:j]
					}
				}
				q.host = hostPart
			}
		case "capability[]":
			if value == "authtype" {
				q.authtype = true
			}
		}
	}
	return q, sc.Err()
}

// readCredentialFile opens the staged document without following a link
// and refuses anything but a bounded regular file.
func readCredentialFile(path string) ([]credfile.Record, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > credfile.MaxBytes {
		return nil, fmt.Errorf("%s is not a regular bounded file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, credfile.MaxBytes))
	if err != nil {
		return nil, err
	}
	return credfile.Parse(data)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, path string, now func() time.Time) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: smith-git-credential get|store|erase")
		return 2
	}
	switch args[0] {
	case "get":
	case "store", "erase":
		// Accepted and ignored: consume the input so git never sees EPIPE.
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxInputBytes))
		return 0
	default:
		// gitcredentials(7): any other operation is silently ignored.
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxInputBytes))
		return 0
	}
	q, err := readQuery(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "smith-git-credential: %v\n", err)
		return 0
	}
	if q.protocol != "https" || q.host == "" {
		return 0
	}
	records, err := readCredentialFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			// A malformed file is a Smith defect worth a line on stderr;
			// git carries on and asks the user, which then fails closed
			// because GIT_TERMINAL_PROMPT is off in the sandbox.
			fmt.Fprintf(stderr, "smith-git-credential: %v\n", err)
		}
		return 0
	}
	rec, ok := credfile.Lookup(records, q.host)
	if !ok {
		return 0
	}
	if q.username != "" && q.username != rec.Username {
		// The URL names another user; this credential is not for it.
		return 0
	}
	if !rec.ExpiresAt.IsZero() && !rec.ExpiresAt.After(now()) {
		return 0
	}
	var out strings.Builder
	if q.authtype {
		// ephemeral depends on the authtype capability and must not be
		// sent without it; when git announced it, say that the value is
		// not worth caching, so no helper down the line stores it.
		out.WriteString("capability[]=authtype\n")
	}
	fmt.Fprintf(&out, "username=%s\npassword=%s\n", rec.Username, rec.Password)
	if !rec.ExpiresAt.IsZero() {
		fmt.Fprintf(&out, "password_expiry_utc=%d\n", rec.ExpiresAt.Unix())
	}
	if q.authtype {
		out.WriteString("ephemeral=1\n")
	}
	_, _ = io.WriteString(stdout, out.String())
	return 0
}
