package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/darkodemic/smith/internal/ops"
)

// HerdrInstallerURL is the official installer script.
const HerdrInstallerURL = "https://herdr.dev/install.sh"

// InstallerFile describes a downloaded installer for the operator to review.
type InstallerFile struct {
	Path   string
	Size   int64
	SHA256 string
}

// DownloadInstaller fetches the installer into dir and reports its hash so
// the operator can inspect it before anything runs. Nothing is executed.
func DownloadInstaller(ctx context.Context, client *http.Client, url, dir string) (InstallerFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return InstallerFile{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return InstallerFile{}, ops.Wrap(ops.CategoryBackend, err, "installer download failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return InstallerFile{}, ops.Newf(ops.CategoryBackend, "installer download returned %s", resp.Status)
	}
	f, err := os.CreateTemp(dir, "herdr-install-*.sh")
	if err != nil {
		return InstallerFile{}, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 4<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return InstallerFile{}, err
	}
	if err := os.Chmod(f.Name(), 0o600); err != nil {
		return InstallerFile{}, err
	}
	return InstallerFile{Path: f.Name(), Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// RunInstaller executes a reviewed installer from its file with `sh`, never
// through a pipe, as the current unprivileged user and with the install
// directory pinned. It refuses to run as root.
func RunInstaller(ctx context.Context, path, installDir string, euid func() int, run func(ctx context.Context, argv, env []string) (string, error)) (string, error) {
	if euid() == 0 {
		return "", ops.New(ops.CategoryUnauthorized, "the Herdr installer must run as the operator, not as root").
			WithRemediation("run `smith install --herdr=yes` without sudo")
	}
	if !filepath.IsAbs(path) {
		return "", ops.New(ops.CategoryInvalidInput, "installer path must be absolute")
	}
	if _, err := os.Stat(path); err != nil {
		return "", ops.Wrap(ops.CategoryNotFound, err, "installer file is missing")
	}
	if installDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		installDir = filepath.Join(home, ".local", "bin")
	}
	env := []string{"HERDR_INSTALL_DIR=" + installDir, "PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}
	return run(ctx, []string{"sh", path}, env)
}

// RunArgvEnv is the default runner for RunInstaller.
func RunArgvEnv(ctx context.Context, argv, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// VersionRelation compares an installed version to the lock.
type VersionRelation string

// Version relations.
const (
	VersionEqual   VersionRelation = "equal"
	VersionOlder   VersionRelation = "older"
	VersionNewer   VersionRelation = "newer"
	VersionUnknown VersionRelation = "unknown"
)

// CompareVersion compares dotted numeric versions; anything unparsable is
// unknown rather than assumed compatible.
func CompareVersion(installed, lock string) VersionRelation {
	a, errA := parseDotted(installed)
	b, errB := parseDotted(lock)
	if errA != nil || errB != nil {
		return VersionUnknown
	}
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		switch {
		case x < y:
			return VersionOlder
		case x > y:
			return VersionNewer
		}
	}
	return VersionEqual
}

// HerdrRemoteFloor is the first Herdr release with endpoint generation 1,
// the stable endpoint `herdr --remote` attaches through. From it on "local
// and remote versions do not need to match", and "a version difference
// alone does not replace or restart a running remote server"
// (herdr.dev/docs/persistence-remote, checked 2026-10-20; ADR-0027 D1).
const HerdrRemoteFloor = "0.9.0"

// HerdrRemoteCompatible reports whether a local Herdr client attaches
// natively to a sandbox server of the given version without Herdr offering
// to replace or stop that server: the same version always does, and any two
// releases at HerdrRemoteFloor or newer do. Unparsable versions do not.
func HerdrRemoteCompatible(client, server string) bool {
	switch CompareVersion(client, server) {
	case VersionEqual:
		return true
	case VersionUnknown:
		return false
	}
	return atLeast(client, HerdrRemoteFloor) && atLeast(server, HerdrRemoteFloor)
}

func atLeast(v, floor string) bool {
	rel := CompareVersion(v, floor)
	return rel == VersionEqual || rel == VersionNewer
}

func parseDotted(v string) ([]int, error) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return nil, errors.New("empty version")
	}
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, fmt.Errorf("version %q: %w", v, err)
		}
		out = append(out, n)
	}
	return out, nil
}
