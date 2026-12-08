package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	core "github.com/darkodemic/smith/internal/client"

	"github.com/darkodemic/smith/internal/ops"
)

// clientConfigDir is the client-local directory for setup manifests, the
// client id and other device-only state (see core.ConfigDir).
func clientConfigDir() (string, error) { return core.ConfigDir() }

// originRE is the shape of a client id: the host name and random hex.
var originRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)

// clientOrigin returns the stable client id, creating it on first use.
func clientOrigin() (string, error) {
	dir, err := clientConfigDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "client-id")
	if data, err := os.ReadFile(p); err == nil {
		id := strings.TrimSpace(string(data))
		if originRE.MatchString(id) {
			return id, nil
		}
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "cannot generate a client id")
	}
	host, _ := os.Hostname()
	host = strings.ToLower(strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			return r
		}
		return '-'
	}, host))
	if len(host) > 20 {
		host = host[:20]
	}
	if host == "" {
		host = "client"
	}
	id := strings.Trim(host+"-"+hex.EncodeToString(b[:]), "-")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	if err := os.WriteFile(p, []byte(id+"\n"), 0o600); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write "+p)
	}
	return id, nil
}

// orDashStr shows an empty value as "(none)".
func orDashStr(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// orDash shows an empty list as "(none)".
func orDash(list []string) string {
	if len(list) == 0 {
		return "(none)"
	}
	return strings.Join(list, ", ")
}
