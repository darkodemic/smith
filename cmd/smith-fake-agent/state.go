package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/uuidx"
)

// meta identifies one fake conversation. identity is derived from the
// sandbox ID so that a resumed conversation can prove it is the same one.
type meta struct {
	Version   int       `json:"version"`
	SandboxID string    `json:"sandbox_id"`
	Identity  string    `json:"identity"`
	CreatedAt time.Time `json:"created_at"`
}

// entry is one transcript line.
type entry struct {
	Seq   int       `json:"seq"`
	TS    time.Time `json:"ts"`
	Event string    `json:"event"`
}

// state is the on-disk layout of one conversation under the state root.
type state struct {
	dir string
	id  string
}

// identityFor derives the stable identity string of a sandbox ID.
func identityFor(sandboxID string) string {
	sum := sha256.Sum256([]byte("smith-fake-agent:" + sandboxID))
	return hex.EncodeToString(sum[:8])
}

func newState(root, sandboxID string) (*state, error) {
	if root == "" || strings.Contains(root, "..") {
		return nil, ops.New(ops.CategoryInvalidInput, "--state-dir must be a path without '..'")
	}
	if !uuidx.Valid(sandboxID) {
		return nil, ops.New(ops.CategoryInvalidInput, "--session-id must be a UUID")
	}
	return &state{dir: filepath.Join(filepath.Clean(root), sandboxID), id: sandboxID}, nil
}

func (s *state) metaPath() string       { return filepath.Join(s.dir, "meta.json") }
func (s *state) transcriptPath() string { return filepath.Join(s.dir, "transcript.jsonl") }
func (s *state) counterPath() string    { return filepath.Join(s.dir, "counter") }
func (s *state) stopPath() string       { return filepath.Join(s.dir, "stop") }
func (s *state) pidPath() string        { return filepath.Join(s.dir, "agent.pid") }
func (s *state) taskPath() string       { return filepath.Join(s.dir, "task") }

// recordTask copies the handed-over task file into the conversation state
// so that a test can read back exactly what the agent received.
func (s *state) recordTask(path string) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "task file not readable")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxTaskBytes))
	if err != nil {
		return ops.Wrap(ops.CategoryPrecondition, err, "task file read failed")
	}
	return atomicWrite(s.taskPath(), data)
}

func (s *state) exists() bool {
	_, err := os.Stat(s.metaPath())
	return err == nil
}

// init creates a brand new conversation. Existing state is a conflict: the
// caller must pass --resume to continue instead of silently starting over.
func (s *state) init(now time.Time) error {
	if s.exists() {
		return ops.Newf(ops.CategoryConflict, "conversation state for %s already exists", s.id).
			WithRemediation("pass --resume to continue the existing conversation")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "state directory not writable")
	}
	m := meta{Version: 1, SandboxID: s.id, Identity: identityFor(s.id), CreatedAt: now.UTC()}
	data, err := json.Marshal(m)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "meta encoding failed")
	}
	if err := atomicWrite(s.metaPath(), data); err != nil {
		return err
	}
	if err := atomicWrite(s.counterPath(), []byte("0")); err != nil {
		return err
	}
	return nil
}

// load reads meta and the counter and validates that the whole state is
// consistent. Missing or corrupt state is a failed precondition.
func (s *state) load() (meta, int, error) {
	var m meta
	data, err := os.ReadFile(s.metaPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, 0, ops.Newf(ops.CategoryPrecondition, "conversation state for %s is missing", s.id).
				WithRemediation("resume is unavailable; start a new conversation explicitly if that is intended")
		}
		return m, 0, ops.Wrap(ops.CategoryPrecondition, err, "conversation meta not readable")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, 0, ops.Wrap(ops.CategoryPrecondition, err, "conversation meta is corrupt")
	}
	if m.SandboxID != s.id || m.Identity != identityFor(s.id) || m.Version != 1 {
		return m, 0, ops.New(ops.CategoryPrecondition, "conversation meta does not belong to this sandbox")
	}
	counterRaw, err := os.ReadFile(s.counterPath())
	if err != nil {
		return m, 0, ops.Wrap(ops.CategoryPrecondition, err, "conversation counter is missing")
	}
	counter, err := strconv.Atoi(strings.TrimSpace(string(counterRaw)))
	if err != nil || counter < 0 {
		return m, 0, ops.New(ops.CategoryPrecondition, "conversation counter is corrupt")
	}
	last, err := s.scanTranscript()
	if err != nil {
		return m, 0, err
	}
	if last != counter {
		return m, 0, ops.Newf(ops.CategoryPrecondition, "conversation transcript ends at %d but counter says %d", last, counter)
	}
	return m, counter, nil
}

// scanTranscript verifies the transcript is well formed and returns the last
// sequence number (0 for an empty transcript).
func (s *state) scanTranscript() (int, error) {
	f, err := os.Open(s.transcriptPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, ops.Wrap(ops.CategoryPrecondition, err, "transcript not readable")
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	last := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return 0, ops.Wrap(ops.CategoryPrecondition, err, "transcript line is corrupt")
		}
		if e.Seq != last+1 {
			return 0, ops.Newf(ops.CategoryPrecondition, "transcript sequence jumps from %d to %d", last, e.Seq)
		}
		last = e.Seq
	}
	if err := sc.Err(); err != nil {
		return 0, ops.Wrap(ops.CategoryPrecondition, err, "transcript read failed")
	}
	return last, nil
}

// append records one event and updates the counter atomically.
func (s *state) append(event string, seq int, now time.Time) error {
	line, err := json.Marshal(entry{Seq: seq, TS: now.UTC(), Event: event})
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "transcript encoding failed")
	}
	f, err := os.OpenFile(s.transcriptPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "transcript not writable")
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return ops.Wrap(ops.CategoryInternal, err, "transcript write failed")
	}
	if err := f.Close(); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "transcript close failed")
	}
	return atomicWrite(s.counterPath(), []byte(strconv.Itoa(seq)))
}

func (s *state) requestStop() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, "state directory not writable")
	}
	return atomicWrite(s.stopPath(), []byte(time.Now().UTC().Format(time.RFC3339Nano)))
}

func (s *state) stopRequested() bool {
	_, err := os.Stat(s.stopPath())
	return err == nil
}

func (s *state) clearStop() { _ = os.Remove(s.stopPath()) }

func (s *state) writePID(pid int) error { return atomicWrite(s.pidPath(), []byte(strconv.Itoa(pid))) }

func (s *state) clearPID() { _ = os.Remove(s.pidPath()) }

func (s *state) readPID() int {
	data, err := os.ReadFile(s.pidPath())
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

// atomicWrite writes data to a temporary file and renames it into place so
// that a crash never leaves a half-written counter or meta file.
func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return ops.Wrap(ops.CategoryInternal, err, fmt.Sprintf("cannot write %s", filepath.Base(path)))
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return ops.Wrap(ops.CategoryInternal, err, fmt.Sprintf("cannot replace %s", filepath.Base(path)))
	}
	return nil
}
