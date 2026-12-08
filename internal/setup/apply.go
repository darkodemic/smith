package setup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/securedir"
)

// StepResult records what happened to one step.
type StepResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Report is the outcome of Apply.
type Report struct {
	Hash      string       `json:"hash"`
	Completed bool         `json:"completed"`
	Results   []StepResult `json:"results"`
	// PartialState is where a failed install apply recorded what it had
	// done so far, so that a re-run repairs and an uninstall removes exactly
	// that; empty when nothing was recorded.
	PartialState string `json:"partial_state,omitempty"`
	// Rollback lists the commands, in reverse step order, that undo the
	// steps completed before a failure. They are printed, never executed.
	Rollback [][]string `json:"rollback,omitempty"`
}

// Applier executes an approved plan. Every side effect goes through a
// function field so tests can observe calls without touching the host.
type Applier struct {
	Euid       func() int
	Run        func(ctx context.Context, argv []string) (string, error)
	WriteFile  func(fc FileChange) error
	Download   func(ctx context.Context, d Download) error
	WriteState func(st *State, path string) error
	// HashFile returns the SHA-256 of an installed file; the manifest records
	// it for binaries and downloads, which the plan cannot hash in advance.
	HashFile func(path string) (string, error)
	// The remaining helpers back the guarded primitives (primitives.go). Nil
	// means the real filesystem.
	ReadLink func(path string) (string, error)
	// ModTime reports a path's modification time; tests replace it.
	ModTime          func(path string) (time.Time, error)
	FileExists       func(path string) bool
	RemoveFile       func(path string) error
	RemoveDirIfEmpty func(dir string) error
	CopyFile         func(src, dst string) error
	// Sleep is the wait between retries of @require-active; tests set it.
	Sleep func(d time.Duration)
	// ReadFile reads an existing file so that a write of identical content
	// is recognised as no change; nil means the real filesystem, read
	// without following a link a non-root account could have planted.
	ReadFile func(path string) ([]byte, error)
	// InstallDir backs the @install-dir primitive: it makes a directory
	// exist with a mode and owner without following links (securedir).
	InstallDir func(path string, mode uint32, owner, group string) error
	StatePath  string
	Now        func() time.Time
	Out        io.Writer

	// written records the files this apply actually changed: absent before,
	// or present with different content. @if-written consults it, so that
	// a restart which exists only to pick up a file happens only when the
	// file changed. It is reset at the start of every Apply.
	written map[string]bool
}

// DefaultApplier wires the real host.
func DefaultApplier(out io.Writer) *Applier {
	return &Applier{
		Euid:       os.Geteuid,
		Run:        runArgv,
		WriteFile:  writeFileChange,
		Download:   downloadArtifact,
		WriteState: func(st *State, path string) error { return st.Save(path) },
		HashFile:   hashFile,
		InstallDir: installDir,
		StatePath:  DefaultStatePath,
		Now:        time.Now,
		Out:        out,
	}
}

// Apply runs the plan. It refuses to run without root, with a hash that does
// not match the plan, or while the plan carries blockers. Steps that do not
// require root are reported as deferred for the operator to run.
func (a *Applier) Apply(ctx context.Context, p *Plan, approvedHash string) (*Report, error) {
	rep := &Report{Hash: p.Hash()}
	if a.Euid() != 0 {
		// The absolute path matters: a bare `sudo smith` runs whatever is
		// installed, which during an upgrade is a different build whose plan
		// hash cannot match this one.
		self := SelfCommand()
		if p.Kind == PlanUninstall {
			return rep, ops.New(ops.CategoryUnauthorized, "uninstall --apply must run as root").
				WithRemediation("review the plan, then run: sudo " + self + " uninstall --apply --approved " + rep.Hash)
		}
		return rep, ops.New(ops.CategoryUnauthorized, "install --apply must run as root").
			WithRemediation("review the plan, then run: sudo " + self + " install --apply --approved " + rep.Hash)
	}
	if approvedHash == "" || approvedHash != rep.Hash {
		command := "smith install"
		if p.Kind == PlanUninstall {
			command = "smith uninstall"
		}
		return rep, ops.New(ops.CategoryPrecondition, "the approved hash does not match this plan; the host or the inputs changed since the plan was reviewed").
			WithRemediation("re-run `" + command + "` as the operator, review the plan again and pass its hash with --approved; if you reviewed with different answer flags, lock or dist path than the apply, the saved plan is what --apply uses")
	}
	if len(p.Blockers) > 0 {
		return rep, ops.New(ops.CategoryPrecondition, "the plan has blockers:\n  - "+strings.Join(p.Blockers, "\n  - ")).
			WithRemediation("resolve every blocker and rebuild the plan")
	}
	a.written = map[string]bool{}
	for _, step := range p.Steps {
		res := StepResult{ID: step.ID}
		switch {
		case !step.RequiresRoot:
			res.Status = "deferred"
			switch {
			case p.Kind == PlanUninstall:
				res.Output = "runs as the operator, not as root; run `smith uninstall --client`"
			case step.ID == "client":
				res.Output = "runs as the operator, not as root; run `smith install --client`"
			default:
				res.Output = "runs as the operator, not as root; see `smith install --herdr`"
			}
		case step.ID == "state" && p.Kind != PlanUninstall:
			st := p.State
			now := a.Now().UTC()
			st.CreatedAt, st.UpdatedAt, st.PlanHash = now, now, rep.Hash
			// The manifest is completed on a copy: the plan, and with it the
			// approved hash, must not change under the operator's feet.
			st.Installed = a.completeManifest(st.Installed)
			if err := a.WriteState(&st, a.statePath()); err != nil {
				res.Status, res.Error = "failed", err.Error()
			} else {
				res.Status = "done"
			}
		default:
			if err := a.runStep(ctx, step, &res); err != nil {
				res.Status, res.Error = "failed", err.Error()
			} else {
				res.Status = "done"
			}
		}
		rep.Results = append(rep.Results, res)
		a.logf("%-16s %s", step.ID, res.Status)
		if res.Status == "failed" {
			done := map[string]bool{}
			for i := len(rep.Results) - 1; i >= 0; i-- {
				if rep.Results[i].Status != "done" {
					continue
				}
				done[rep.Results[i].ID] = true
				for _, s := range p.Steps {
					if s.ID == rep.Results[i].ID {
						rep.Rollback = append(rep.Rollback, s.Rollback...)
					}
				}
			}
			// An install that stops half way still records what it did, so
			// the host is never left with Smith pieces nobody has a list of.
			if p.Kind != PlanUninstall {
				st := p.State
				now := a.Now().UTC()
				st.CreatedAt, st.UpdatedAt, st.PlanHash = now, now, rep.Hash
				st.Partial, st.FailedStep = true, step.ID
				st.Installed = a.completeManifest(st.Installed.restrictTo(done, step.ID, step.RevertFilesOnFailure))
				if err := a.WriteState(&st, a.statePath()); err == nil {
					rep.PartialState = a.statePath()
				} else {
					a.logf("partial setup-state could not be written: %v", err)
				}
			}
			return rep, ops.New(ops.CategoryBackend, fmt.Sprintf("step %s failed: %s", step.ID, res.Error)).
				WithRemediation("read the step output above, fix the cause, and re-run `smith install` then `--apply`: the plan is idempotent and repairs a partial install; `smith uninstall` removes exactly what was installed")
		}
	}
	rep.Completed = true
	return rep, nil
}

// completeManifest fills in the checksums of files the plan copied rather
// than wrote, now that they exist. A file that cannot be hashed keeps an
// empty checksum, and uninstall then leaves it alone and says so.
func (a *Applier) completeManifest(m *Manifest) *Manifest {
	if m == nil || a.HashFile == nil {
		return m
	}
	cp := *m
	cp.Binaries = append([]ManifestFile(nil), m.Binaries...)
	cp.Downloads = append([]ManifestFile(nil), m.Downloads...)
	for i := range cp.Binaries {
		if sum, err := a.HashFile(cp.Binaries[i].Path); err == nil {
			cp.Binaries[i].SHA256 = sum
		}
	}
	for i := range cp.Downloads {
		if sum, err := a.HashFile(cp.Downloads[i].Path); err == nil {
			cp.Downloads[i].SHA256 = sum
		}
	}
	return &cp
}

func hashFile(path string) (string, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (a *Applier) statePath() string {
	if a.StatePath != "" {
		return a.StatePath
	}
	return DefaultStatePath
}

func (a *Applier) logf(format string, args ...any) {
	if a.Out != nil {
		fmt.Fprintf(a.Out, format+"\n", args...)
	}
}

func (a *Applier) runStep(ctx context.Context, step Step, res *StepResult) error {
	var out strings.Builder
	for _, d := range step.Downloads {
		if a.downloadPresent(d) {
			fmt.Fprintf(&out, "present %s (installed earlier with the recorded checksums; not downloaded again)\n", d.Dest)
			continue
		}
		if err := a.Download(ctx, d); err != nil {
			return fmt.Errorf("download %s: %w", d.URL, err)
		}
		fmt.Fprintf(&out, "downloaded %s -> %s\n", d.URL, d.Dest)
	}
	// What the files held before this step wrote them, so that a step whose
	// command then fails can put them back (RevertFilesOnFailure).
	type prior struct {
		content []byte
		existed bool
	}
	before := map[string]prior{}
	for _, f := range step.Files {
		if a.unchanged(f) {
			fmt.Fprintf(&out, "unchanged %s\n", f.Path)
			continue
		}
		if step.RevertFilesOnFailure {
			old, err := a.readFile(f.Path)
			before[f.Path] = prior{content: old, existed: err == nil}
		}
		if err := a.WriteFile(f); err != nil {
			return fmt.Errorf("write %s: %w", f.Path, err)
		}
		if a.written == nil {
			a.written = map[string]bool{}
		}
		a.written[f.Path] = true
		fmt.Fprintf(&out, "wrote %s\n", f.Path)
	}
	revert := func() {
		if !step.RevertFilesOnFailure {
			return
		}
		for _, f := range step.Files {
			old, ok := before[f.Path]
			if !ok {
				continue
			}
			var err error
			if old.existed {
				err = a.WriteFile(FileChange{Path: f.Path, Mode: f.Mode, Owner: f.Owner, Group: f.Group, Content: string(old.content)})
			} else {
				err = a.removeFile(f.Path)
			}
			if err != nil {
				fmt.Fprintf(&out, "could not restore %s: %v\n", f.Path, err)
				continue
			}
			delete(a.written, f.Path)
			fmt.Fprintf(&out, "restored %s to what it held before this step\n", f.Path)
		}
	}
	for _, argv := range step.Commands {
		if len(argv) == 0 {
			return errors.New("empty command in plan")
		}
		if isPrimitive(argv) {
			fmt.Fprintf(&out, "%s\n", shellQuote(argv))
			if err := a.primitive(ctx, argv, &out); err != nil {
				revert()
				res.Output = out.String()
				return err
			}
			continue
		}
		o, err := a.Run(ctx, argv)
		fmt.Fprintf(&out, "$ %s\n%s", shellQuote(argv), o)
		if err != nil {
			revert()
			res.Output = out.String()
			return fmt.Errorf("%s: %w", shellQuote(argv), err)
		}
	}
	res.Output = out.String()
	return nil
}

// downloadPresent reports whether every file a download leaves on the host
// is already there with the checksum an earlier apply recorded for it, so
// that a re-apply on a host without network access (or behind a proxy that
// sudo's environment does not carry) still goes through.
func (a *Applier) downloadPresent(d Download) bool {
	if len(d.Installed) == 0 {
		return false
	}
	for _, target := range downloadTargets(d) {
		want, ok := d.Installed[target]
		if !ok || want == "" {
			return false
		}
		got, err := a.hashFile(target)
		if err != nil || !strings.EqualFold(got, want) {
			return false
		}
	}
	return true
}

// hostPath is the PATH every host command runs with, and the one its
// executable is resolved from: under sudo without secure_path the parent's
// PATH is the operator's, and an `install` found there is not the system's.
const hostPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func runArgv(ctx context.Context, argv []string) (string, error) {
	path, err := lookHostPath(argv[0])
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Env = []string{"PATH=" + hostPath, "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// lookHostPath resolves a command name against hostPath only; an absolute
// path is taken as is.
func lookHostPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return exec.LookPath(name)
	}
	for _, dir := range strings.Split(hostPath, ":") {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// unchanged reports whether the file already holds exactly this content.
// Mode and ownership are not compared: a drift there is repaired by the
// write, but it is not a reason to restart what reads the file.
func (a *Applier) unchanged(fc FileChange) bool {
	current, err := a.readFile(fc.Path)
	return err == nil && string(current) == fc.Content
}

func (a *Applier) readFile(path string) ([]byte, error) {
	if a.ReadFile != nil {
		return a.ReadFile(path)
	}
	return securedir.ReadFile(path)
}

// writeFileChange writes atomically, then sets mode and ownership. It goes
// through securedir: root writes some of these files below directories the
// runtime account owns (its home holds the rootless Docker drop-in), where a
// symbolic link that account planted must never redirect the write or the
// ownership change. Parent directories created inside the account's space
// are handed to the account, or systemd --user refuses to read the drop-in.
func writeFileChange(fc FileChange) error {
	uid, gid, err := lookupIDs(fc.Owner, fc.Group)
	if err != nil {
		return err
	}
	return securedir.WriteFile(fc.Path, []byte(fc.Content), fc.Mode, uid, gid)
}

// installDir is the real @install-dir: `install -d -m MODE -o OWNER -g
// GROUP` without following a link at any component (securedir.EnsureDir).
func installDir(path string, mode uint32, owner, group string) error {
	uid, gid, err := lookupIDs(owner, group)
	if err != nil {
		return err
	}
	_, err = securedir.EnsureDir(path, mode, uid, gid)
	return err
}

func lookupIDs(owner, group string) (int, int, error) {
	uid, gid := 0, 0
	if owner != "" && owner != "root" {
		u, err := user.Lookup(owner)
		if err != nil {
			return 0, 0, err
		}
		if uid, err = strconv.Atoi(u.Uid); err != nil {
			return 0, 0, fmt.Errorf("uid of %s is not numeric: %w", owner, err)
		}
		if gid, err = strconv.Atoi(u.Gid); err != nil {
			return 0, 0, fmt.Errorf("gid of %s is not numeric: %w", owner, err)
		}
	}
	if group != "" && group != "root" {
		g, err := user.LookupGroup(group)
		if err != nil {
			return 0, 0, err
		}
		gid, _ = strconv.Atoi(g.Gid)
	}
	return uid, gid, nil
}

// downloadArtifact fetches an artifact, verifies its SHA-256 and installs
// it, unpacking selected tarball members when requested.
func downloadArtifact(ctx context.Context, d Download) error {
	return DownloadTo(ctx, http.DefaultClient, d)
}

// DownloadTo is downloadArtifact with an explicit client for tests.
func DownloadTo(ctx context.Context, client *http.Client, d Download) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	tmp, err := os.CreateTemp("", "smith-download-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, 512<<20)); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, d.SHA256) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", got, d.SHA256)
	}
	mode := os.FileMode(d.Mode)
	if mode == 0 {
		mode = 0o644
	}
	if d.Unpack == nil {
		if err := os.MkdirAll(filepath.Dir(d.Dest), 0o755); err != nil {
			return err
		}
		return copyFile(tmp.Name(), d.Dest, mode)
	}
	return unpackMembers(tmp.Name(), d.Dest, mode, d.Unpack)
}

// copyFile installs src at dst by writing a temporary file beside dst and
// renaming it into place: a running executable at dst (the operator's own
// herdr, a rootless helper script a user manager is executing) cannot be
// truncated in place, and a crash never leaves a half-written file behind.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	return writeReplacing(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}

// writeReplacing writes dst atomically from fill: temporary file in the
// same directory, mode set before the rename, fsync, rename.
func writeReplacing(dst string, mode os.FileMode, fill func(io.Writer) error) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".smith-install-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpName) }
	if err := fill(tmp); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func unpackMembers(archive, dest string, mode os.FileMode, spec *UnpackSpec) error {
	f, err := os.Open(filepath.Clean(archive))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	want := map[string]bool{}
	for _, m := range spec.Members {
		want[m] = true
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	found := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		if !want[name] || hdr.Typeflag != tar.TypeReg {
			continue
		}
		parts := strings.Split(name, "/")
		if spec.Strip >= len(parts) {
			return fmt.Errorf("strip %d removes the whole path %q", spec.Strip, name)
		}
		rel := filepath.Join(parts[spec.Strip:]...)
		if strings.Contains(rel, "..") {
			return fmt.Errorf("refusing path traversal in %q", name)
		}
		target := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := writeReplacing(target, mode, func(w io.Writer) error {
			_, err := io.Copy(w, io.LimitReader(tr, 64<<20))
			return err
		}); err != nil {
			return err
		}
		found++
	}
	if found != len(spec.Members) {
		return fmt.Errorf("archive provided %d of %d requested members", found, len(spec.Members))
	}
	return nil
}
