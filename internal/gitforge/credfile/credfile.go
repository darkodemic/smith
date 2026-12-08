// Package credfile is the on-disk format of the git credential Smith stages
// into a sandbox (ADR-0015 Decision 2). The daemon writes it, the in-image
// supervisor validates and places it under /run/smith-git, the credential
// helper and the gh shim read it. It depends on nothing but the standard
// library so that the helper binary stays small.
//
// The document is a sequence of records separated by one blank line. Each
// record is a set of key=value lines, in the same spirit as the git
// credential protocol: host, username, password and an optional
// password_expiry_utc (Unix seconds). Hosts are unique within a document.
package credfile

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultDir is the tmpfs directory that holds the staged credential inside
// a sandbox runtime. It is created root-owned with the sandbox group so that
// only the sandbox user can traverse it.
const DefaultDir = "/run/smith-git"

// FileName is the staged document name under DefaultDir.
const FileName = "credential"

// DefaultPath is the full path of the staged document.
const DefaultPath = DefaultDir + "/" + FileName

// MaxBytes bounds a document; a credential file is a few hundred bytes.
const MaxBytes = 64 << 10

// Record is one host's credential.
type Record struct {
	Host     string
	Username string
	Password string
	// ExpiresAt is the zero time when the expiry is unknown.
	ExpiresAt time.Time
}

// Format renders records in canonical order. Keys with empty values are
// omitted; a zero ExpiresAt writes no password_expiry_utc line.
func Format(records []Record) []byte {
	var b bytes.Buffer
	for i, r := range records {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "host=%s\nusername=%s\npassword=%s\n", r.Host, r.Username, r.Password)
		if !r.ExpiresAt.IsZero() {
			fmt.Fprintf(&b, "password_expiry_utc=%d\n", r.ExpiresAt.Unix())
		}
	}
	return b.Bytes()
}

// Validate checks that the record can be written without ambiguity: every
// field is a single line without NUL bytes and the required ones are set.
func (r Record) Validate() error {
	if r.Host == "" || r.Username == "" || r.Password == "" {
		return errors.New("credential record needs host, username and password")
	}
	for name, v := range map[string]string{"host": r.Host, "username": r.Username, "password": r.Password} {
		if strings.ContainsAny(v, "\x00\n\r") {
			return fmt.Errorf("credential %s contains a control character", name)
		}
	}
	if strings.ContainsAny(r.Host, " \t=/") {
		return fmt.Errorf("credential host %q is not a bare host name", r.Host)
	}
	return nil
}

// Parse decodes a document. It is strict: unknown keys, duplicate keys in a
// record, duplicate hosts, malformed lines and incomplete records are
// errors, because the only writer is Smith itself and a half-understood
// credential must never be handed to git.
func Parse(data []byte) ([]Record, error) {
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("credential document exceeds %d bytes", MaxBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("credential document contains a NUL byte")
	}
	var out []Record
	seenHosts := map[string]bool{}
	var cur *Record
	seen := map[string]bool{}
	flush := func() error {
		if cur == nil {
			return nil
		}
		if err := cur.Validate(); err != nil {
			return err
		}
		hostKey := strings.ToLower(cur.Host)
		if seenHosts[hostKey] {
			return fmt.Errorf("credential document lists host %s twice", cur.Host)
		}
		seenHosts[hostKey] = true
		out = append(out, *cur)
		cur = nil
		seen = map[string]bool{}
		return nil
	}
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if err := flush(); err != nil {
				return nil, err
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("credential document line %d is not key=value", n+1)
		}
		if seen[key] {
			return nil, fmt.Errorf("credential document line %d repeats %s within one record", n+1, key)
		}
		seen[key] = true
		if cur == nil {
			cur = &Record{}
		}
		switch key {
		case "host":
			cur.Host = value
		case "username":
			cur.Username = value
		case "password":
			cur.Password = value
		case "password_expiry_utc":
			secs, err := strconv.ParseInt(value, 10, 64)
			if err != nil || secs <= 0 {
				return nil, fmt.Errorf("credential document line %d has an invalid password_expiry_utc", n+1)
			}
			cur.ExpiresAt = time.Unix(secs, 0).UTC()
		default:
			return nil, fmt.Errorf("credential document line %d has unknown key %q", n+1, key)
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("credential document holds no record")
	}
	return out, nil
}

// Lookup returns the record for a host, matched case-insensitively. It is
// the one decision the credential helper makes: answer for a staged host,
// stay silent for every other one.
func Lookup(records []Record, host string) (Record, bool) {
	want := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if want == "" {
		return Record{}, false
	}
	for _, r := range records {
		if strings.ToLower(r.Host) == want {
			return r, true
		}
	}
	return Record{}, false
}
