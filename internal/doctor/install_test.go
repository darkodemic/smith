package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/paths"
	"github.com/darkodemic/smith/internal/setup"
	"github.com/darkodemic/smith/internal/version"
)

// usePackagePaths switches the build's install paths to the package layout
// for one test and restores the tarball defaults afterwards.
func usePackagePaths(t *testing.T) {
	t.Helper()
	saved := [6]string{paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode}
	paths.Bindir, paths.Libexecdir, paths.Datadir = "/usr/bin", "/usr/lib/smith", "/usr/share/smith"
	paths.Unitdir, paths.Sysconfdir, paths.Mode = "/usr/lib/systemd/system", "/etc", paths.ModePackage
	t.Cleanup(func() {
		paths.Bindir, paths.Libexecdir, paths.Datadir, paths.Unitdir, paths.Sysconfdir, paths.Mode = saved[0], saved[1], saved[2], saved[3], saved[4], saved[5]
	})
}

func installInputs(t *testing.T, present map[string]bool, versions map[string]string) Inputs {
	t.Helper()
	return Inputs{Facts: facts(t), Lock: lock(t), StateErr: ops.New(ops.CategoryNotFound, "setup-state not found"),
		FileExists: func(p string) bool { return present[p] },
		BinaryVersion: func(_ context.Context, p string) (string, error) {
			v, ok := versions[p]
			if !ok {
				return "", errors.New("exec format error")
			}
			return v, nil
		}}
}

func TestInstallCheckIsAbsentInTarballMode(t *testing.T) {
	r := Run(context.Background(), installInputs(t, map[string]bool{}, nil))
	if c := byID(r, "install"); c.Status != "MISSING" {
		t.Fatalf("tarball mode must not add an install check, got %+v", c)
	}
}

func TestInstallCheckInPackageMode(t *testing.T) {
	usePackagePaths(t)
	all := map[string]bool{}
	for name, dir := range setup.BinaryDests() {
		all[dir+"/"+name] = true
	}
	same := map[string]string{
		"/usr/bin/smithd":       "smithd " + version.String() + "\n",
		"/usr/bin/smith-egress": "smith-egress " + version.String() + "\n",
	}

	t.Run("all binaries from the same build pass", func(t *testing.T) {
		c := byID(Run(context.Background(), installInputs(t, all, same)), "install")
		if c.Status != StatusPass || !strings.Contains(c.Detail, "/usr/bin") || !strings.Contains(c.Detail, "/usr/lib/smith") || !strings.Contains(c.Detail, version.Version) {
			t.Fatalf("check = %+v", c)
		}
	})
	t.Run("a missing package binary fails", func(t *testing.T) {
		some := map[string]bool{}
		for k, v := range all {
			some[k] = v
		}
		delete(some, "/usr/lib/smith/smith-ingress")
		c := byID(Run(context.Background(), installInputs(t, some, same)), "install")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "/usr/lib/smith/smith-ingress") || !strings.Contains(c.Remediation, "reinstall") {
			t.Fatalf("check = %+v", c)
		}
	})
	t.Run("a stale tarball install is two installations", func(t *testing.T) {
		both := map[string]bool{setup.TarballDaemonPath: true}
		for k, v := range all {
			both[k] = v
		}
		c := byID(Run(context.Background(), installInputs(t, both, same)), "install")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "two installations") || !strings.Contains(c.Remediation, "sudo /usr/local/bin/smith uninstall") {
			t.Fatalf("check = %+v", c)
		}
	})
	t.Run("a daemon from another build fails with the upgrade remediation", func(t *testing.T) {
		other := map[string]string{
			"/usr/bin/smithd":       "smithd v9.9.9 (deadbeef, 2026-01-01T00:00:00Z)\n",
			"/usr/bin/smith-egress": same["/usr/bin/smith-egress"],
		}
		c := byID(Run(context.Background(), installInputs(t, all, other)), "install")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "/usr/bin/smithd is v9.9.9") || strings.Contains(c.Detail, "smith-egress is") {
			t.Fatalf("check = %+v", c)
		}
		if c.Remediation != "upgrade the package so smith and smithd come from the same build" {
			t.Fatalf("remediation = %q", c.Remediation)
		}
	})
	t.Run("a daemon that does not answer --version fails", func(t *testing.T) {
		c := byID(Run(context.Background(), installInputs(t, all, map[string]string{})), "install")
		if c.Status != StatusFail || !strings.Contains(c.Detail, "did not report a version") {
			t.Fatalf("check = %+v", c)
		}
	})
	t.Run("without the hooks the check is a warning, never a pass", func(t *testing.T) {
		in := installInputs(t, all, same)
		in.BinaryVersion = nil
		if c := byID(Run(context.Background(), in), "install"); c.Status != StatusWarn {
			t.Fatalf("check = %+v", c)
		}
		in.FileExists = nil
		if c := byID(Run(context.Background(), in), "install"); c.Status != StatusWarn {
			t.Fatalf("check = %+v", c)
		}
	})
}

func TestParseDaemonVersion(t *testing.T) {
	for in, want := range map[string]string{
		"smithd v0.1.0 (f38c41b, 2026-09-22T10:00:00Z)\n": "v0.1.0",
		"smith-egress dev (none, unknown)":                "dev",
		"":                                                "(no output)",
		"flag provided but not defined: -version": "flag provided but not defined: -version",
	} {
		if got := parseDaemonVersion(in); got != want {
			t.Errorf("parseDaemonVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
