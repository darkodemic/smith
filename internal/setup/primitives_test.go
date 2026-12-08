package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// primApplier is a fake applier whose Run answers from a script keyed by the
// joined argv; unlisted commands succeed with empty output.
func primApplier(script map[string]string, fail map[string]bool) (*Applier, *[][]string) {
	var runs [][]string
	a := &Applier{
		Run: func(_ context.Context, argv []string) (string, error) {
			runs = append(runs, argv)
			key := strings.Join(argv, " ")
			if fail[key] {
				return "", errors.New("exit 1")
			}
			return script[key], nil
		},
		HashFile:   func(string) (string, error) { return "abc", nil },
		FileExists: func(p string) bool { return !strings.Contains(p, "missing") },
		ReadLink:   func(string) (string, error) { return "/usr/local/bin/smithd (deleted)", nil },
		RemoveFile: func(string) error { return nil },
		InstallDir: func(string, uint32, string, string) error { return nil },
	}
	return a, &runs
}

// A unit must stay active over several probes and must not have been
// restarted (review finding D-I8): one "active" answer followed by a death
// is a failed step.
func TestRequireActiveNeedsAStableUnit(t *testing.T) {
	ctx := context.Background()
	answers := []string{"activating", "active", "inactive", "active", "active", "active"}
	a, _ := primApplier(map[string]string{"systemctl show -p NRestarts --value d.service": "0\n"}, nil)
	a.Sleep = func(time.Duration) {}
	base := a.Run
	a.Run = func(ctx context.Context, argv []string) (string, error) {
		if strings.Join(argv, " ") == "systemctl is-active d.service" {
			s := answers[0]
			if len(answers) > 1 {
				answers = answers[1:]
			}
			return s + "\n", nil
		}
		return base(ctx, argv)
	}
	var out strings.Builder
	if err := a.primitive(ctx, []string{PrimRequireActive, "d.service"}, &out); err != nil {
		t.Fatalf("a unit that settles active passes: %v\n%s", err, out.String())
	}
	// Restarted by systemd in the meantime: not installed.
	answers = []string{"active", "active", "active"}
	a2, _ := primApplier(map[string]string{"systemctl is-active r.service": "active\n", "systemctl show -p NRestarts --value r.service": "2\n"}, nil)
	a2.Sleep = func(time.Duration) {}
	if err := a2.primitive(ctx, []string{PrimRequireActive, "r.service"}, &out); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatalf("a restarted unit must fail the step: %v", err)
	}
	// Never active within the probes: fails.
	a3, _ := primApplier(map[string]string{"systemctl is-active n.service": "activating\n"}, nil)
	a3.Sleep = func(time.Duration) {}
	if err := a3.primitive(ctx, []string{PrimRequireActive, "n.service"}, &out); err == nil {
		t.Fatal("a unit that never comes up must fail the step")
	}
}

func joinedRuns(runs *[][]string) string {
	var b strings.Builder
	for _, r := range *runs {
		b.WriteString(strings.Join(r, " "))
		b.WriteString("\n")
	}
	return b.String()
}

func TestPrimitivesActOnlyWhenTheirConditionHolds(t *testing.T) {
	ctx := context.Background()
	var out strings.Builder

	// Unit present: guarded argv runs. Unit absent: skipped, nothing else runs.
	a, runs := primApplier(nil, map[string]bool{"systemctl cat gone.service": true})
	if err := a.primitive(ctx, []string{PrimIfUnit, "smithd.service", "--", "systemctl", "stop", "smithd.service"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := a.primitive(ctx, []string{PrimIfUnit, "gone.service", "--", "systemctl", "stop", "gone.service"}, &out); err != nil {
		t.Fatal(err)
	}
	got := joinedRuns(runs)
	if !strings.Contains(got, "systemctl stop smithd.service") || strings.Contains(got, "systemctl stop gone.service") {
		t.Fatalf("guard misbehaved:\n%s", got)
	}
	if !strings.Contains(out.String(), "skipped: unit gone.service is not present") {
		t.Fatalf("skip must be explained: %s", out.String())
	}

	// Checksum guard: matching file removed, differing file kept, missing file fine.
	out.Reset()
	removed := []string{}
	a, _ = primApplier(nil, nil)
	a.RemoveFile = func(p string) error { removed = append(removed, p); return nil }
	for _, c := range [][]string{{PrimRmIfSHA256, "/etc/x", "abc"}, {PrimRmIfSHA256, "/etc/y", "other"}, {PrimRmIfSHA256, "/etc/missing", "abc"}} {
		if err := a.primitive(ctx, c, &out); err != nil {
			t.Fatal(err)
		}
	}
	if len(removed) != 1 || removed[0] != "/etc/x" {
		t.Fatalf("removed = %v", removed)
	}
	if !strings.Contains(out.String(), "kept /etc/y: content differs") || !strings.Contains(out.String(), "/etc/missing is already gone") {
		t.Fatalf("output = %s", out.String())
	}

	// Restart only when the running executable is not the installed file.
	out.Reset()
	a, runs = primApplier(map[string]string{"systemctl show -p MainPID --value smithd.service": "4242\n"}, nil)
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, "smithd.service", "/usr/local/bin/smithd"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedRuns(runs), "systemctl restart smithd.service") {
		t.Fatalf("a replaced binary must restart the unit:\n%s", joinedRuns(runs))
	}
	a.ReadLink = func(string) (string, error) { return "/usr/local/bin/smithd", nil }
	*runs = nil
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, "smithd.service", "/usr/local/bin/smithd"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joinedRuns(runs), "restart") {
		t.Fatalf("an unchanged binary must not restart:\n%s", joinedRuns(runs))
	}
	a, runs = primApplier(map[string]string{"systemctl show -p MainPID --value smithd.service": "0\n"}, nil)
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, "smithd.service", "/usr/local/bin/smithd"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joinedRuns(runs), "restart") {
		t.Fatal("a stopped unit is not restarted here")
	}

	// stop-units parses the listing and stops what it finds.
	out.Reset()
	a, runs = primApplier(map[string]string{"systemctl list-units --plain --no-legend --all smith-ingress@*": "smith-ingress@a.service loaded active running x\nsmith-ingress@b.service loaded active running y\n"}, nil)
	if err := a.primitive(ctx, []string{PrimStopUnits, "smith-ingress@*"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedRuns(runs), "systemctl stop smith-ingress@a.service smith-ingress@b.service") {
		t.Fatalf("stop-units:\n%s", joinedRuns(runs))
	}

	// stop-runtime-containers goes through the account's docker and stops
	// every id it lists, or does nothing when the daemon does not answer.
	out.Reset()
	a, runs = primApplier(nil, nil)
	a.Run = func(_ context.Context, argv []string) (string, error) {
		*runs = append(*runs, argv)
		if strings.HasSuffix(strings.Join(argv, " "), "docker ps -q") {
			return "aaa\nbbb\n", nil
		}
		return "", nil
	}
	if err := a.primitive(ctx, []string{PrimStopRuntimeContainers, "smith-runtime", "997"}, &out); err != nil {
		t.Fatal(err)
	}
	last := strings.Join((*runs)[len(*runs)-1], " ")
	if !strings.HasPrefix(last, "systemd-run --machine=smith-runtime@.host --user --pipe --wait --collect --quiet /usr/bin/env") || !strings.Contains(last, "DOCKER_HOST=unix:///run/user/997/docker.sock") || !strings.HasSuffix(last, "docker stop -t 30 aaa bbb") {
		t.Fatalf("docker stop argv = %s", last)
	}

	// Membership guard (T-0030): a listed member is removed, a non-member
	// and a missing group are skipped with the reason, never failed.
	out.Reset()
	a, runs = primApplier(map[string]string{"getent group smith-control": "smith-control:x:960:alice,smith-operator\n"}, map[string]bool{"getent group gone": true})
	for _, c := range [][]string{
		{PrimIfMember, "smith-operator", "smith-control", "--", "gpasswd", "-d", "smith-operator", "smith-control"},
		{PrimIfMember, "nobody", "smith-control", "--", "gpasswd", "-d", "nobody", "smith-control"},
		{PrimIfMember, "alice", "gone", "--", "gpasswd", "-d", "alice", "gone"},
	} {
		if err := a.primitive(ctx, c, &out); err != nil {
			t.Fatal(err)
		}
	}
	got = joinedRuns(runs)
	if !strings.Contains(got, "gpasswd -d smith-operator smith-control") || strings.Contains(got, "gpasswd -d nobody") || strings.Contains(got, "gpasswd -d alice gone") {
		t.Fatalf("membership guard misbehaved:\n%s", got)
	}
	if !strings.Contains(out.String(), "skipped: nobody is not a member of smith-control") || !strings.Contains(out.String(), "skipped: group gone does not exist") {
		t.Fatalf("skips must be explained: %s", out.String())
	}

	// Active-unit guard and nesting (T-0031): the guarded argv runs only
	// when the outer and the inner condition hold, and each skip names its
	// own reason.
	out.Reset()
	a, runs = primApplier(nil, map[string]bool{"systemctl is-active --quiet user@957.service": true})
	for _, c := range [][]string{
		{PrimIfActive, "user@956.service", "--", "echo", "active-alone"},
		{PrimIfActive, "user@957.service", "--", "echo", "inactive-alone"},
		{PrimIfExists, "/opt/missing-tool", "--", PrimIfActive, "user@956.service", "--", "echo", "tool-missing"},
		{PrimIfExists, "/opt/tool", "--", PrimIfActive, "user@957.service", "--", "echo", "manager-down"},
		{PrimIfExists, "/opt/tool", "--", PrimIfActive, "user@956.service", "--", "echo", "both-hold"},
	} {
		if err := a.primitive(ctx, c, &out); err != nil {
			t.Fatal(err)
		}
	}
	got = joinedRuns(runs)
	for _, ran := range []string{"echo active-alone", "echo both-hold"} {
		if !strings.Contains(got, ran) {
			t.Fatalf("%q must run:\n%s", ran, got)
		}
	}
	for _, skipped := range []string{"echo inactive-alone", "echo tool-missing", "echo manager-down"} {
		if strings.Contains(got, skipped) {
			t.Fatalf("%q must not run:\n%s", skipped, got)
		}
	}
	for _, why := range []string{"skipped: unit user@957.service is not active", "skipped: /opt/missing-tool does not exist"} {
		if !strings.Contains(out.String(), why) {
			t.Fatalf("skip must say %q: %s", why, out.String())
		}
	}

	// Unknown primitive and bad arity are errors, not silent no-ops.
	if err := a.primitive(ctx, []string{"@nope"}, &out); err == nil {
		t.Fatal("unknown primitive must fail")
	}
	if err := a.primitive(ctx, []string{PrimRmIfSHA256, "/only-one"}, &out); err == nil {
		t.Fatal("missing argument must fail")
	}
	if err := a.primitive(ctx, []string{PrimIfUnit, "u.service"}, &out); err == nil {
		t.Fatal("a guard without -- ARGV must fail")
	}
}

// TestRmIfSymlinkOnlyRemovesSetupsOwnLink covers the guard that lets
// uninstall clean up a link to a file setup does not own. A checksum guard
// cannot do this job: it would hash the distribution's file, which changes
// with every update of it.
func TestRmIfSymlinkOnlyRemovesSetupsOwnLink(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	target := filepath.Join(dir, "docker")
	other := filepath.Join(dir, "podman")
	for _, f := range []string{target, other} {
		if err := os.WriteFile(f, []byte("binary"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")

	// The real filesystem, not the fake: this primitive is about link
	// semantics, so stubbing readlink and remove would test nothing.
	a := &Applier{Run: func(context.Context, []string) (string, error) { return "", nil }}
	var out strings.Builder

	// Missing: nothing to do, and not an error, so an uninstall of a
	// partially applied host does not stop here.
	if err := a.primitive(ctx, []string{PrimRmIfSymlink, link, target}, &out); err != nil {
		t.Fatalf("missing link: %v", err)
	}

	// A link somewhere else is left alone: another tool may own it.
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if err := a.primitive(ctx, []string{PrimRmIfSymlink, link, target}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("a link to another target must survive")
	}
	if !strings.Contains(out.String(), "left alone") {
		t.Fatalf("output = %q", out.String())
	}

	// A regular file at that path is never removed, whatever it contains.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("real file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.primitive(ctx, []string{PrimRmIfSymlink, link, target}, &out); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(link); err != nil || string(data) != "real file" {
		t.Fatalf("a regular file must survive: %q %v", data, err)
	}

	// Setup's own link is removed, and the target is untouched.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := a.primitive(ctx, []string{PrimRmIfSymlink, link, target}, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Fatal("setup's own link must be removed")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("the target must never be touched")
	}
	if err := a.primitive(ctx, []string{PrimRmIfSymlink, link}, &out); err == nil {
		t.Fatal("the primitive needs both a path and a target")
	}
}

// TestRestartIfReplacedAlsoWatchesTheUnitFile covers the case the first
// ADR-0009 apply hit on the host: smithd was in a restart loop from an
// earlier manual restart, so it picked up the new binary on its own before
// the systemd-units step wrote the new unit. The guard then saw the running
// process on the installed binary and skipped the restart, leaving the unit
// change, and with it the egress token directory, unapplied.
func TestRestartIfReplacedAlsoWatchesTheUnitFile(t *testing.T) {
	ctx := context.Background()
	const unit, binary, unitFile = "smithd.service", "/usr/local/bin/smithd", "/etc/systemd/system/smithd.service"
	script := map[string]string{"systemctl show -p MainPID --value " + unit: "4242\n"}
	started := time.Date(2026, 9, 7, 16, 39, 27, 0, time.UTC)

	// The running process is the installed binary and the unit predates it:
	// nothing to do, so a re-apply that changed nothing restarts nothing.
	a, runs := primApplier(script, nil)
	a.ReadLink = func(string) (string, error) { return binary, nil }
	a.ModTime = func(p string) (time.Time, error) {
		if p == unitFile {
			return started.Add(-time.Minute), nil
		}
		return started, nil
	}
	var out strings.Builder
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, unit, binary, unitFile}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joinedRuns(runs), "systemctl restart") {
		t.Fatalf("nothing changed, so nothing must restart:\n%s", joinedRuns(runs))
	}

	// The unit was written after the process started: restart, even though
	// the binary is already the installed one.
	a, runs = primApplier(script, nil)
	a.ReadLink = func(string) (string, error) { return binary, nil }
	a.ModTime = func(p string) (time.Time, error) {
		if p == unitFile {
			return started.Add(13 * time.Second), nil
		}
		return started, nil
	}
	out.Reset()
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, unit, binary, unitFile}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedRuns(runs), "systemctl restart "+unit) {
		t.Fatalf("a newer unit file must restart the unit:\n%s", joinedRuns(runs))
	}
	if !strings.Contains(out.String(), unitFile+" was written after") {
		t.Fatalf("the reason must be stated: %s", out.String())
	}

	// A replaced binary still restarts on its own, with no unit file given.
	a, runs = primApplier(script, nil)
	a.ReadLink = func(string) (string, error) { return binary + " (deleted)", nil }
	out.Reset()
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, unit, binary}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(joinedRuns(runs), "systemctl restart "+unit) {
		t.Fatalf("a replaced binary must restart:\n%s", joinedRuns(runs))
	}

	// A unit that is not running is left to the enable step.
	a, runs = primApplier(map[string]string{"systemctl show -p MainPID --value " + unit: "0\n"}, nil)
	out.Reset()
	if err := a.primitive(ctx, []string{PrimRestartIfReplaced, unit, binary, unitFile}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(joinedRuns(runs), "systemctl restart") || !strings.Contains(out.String(), "not running") {
		t.Fatalf("runs=%s out=%s", joinedRuns(runs), out.String())
	}
}
