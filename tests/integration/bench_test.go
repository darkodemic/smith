//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/sandbox"
)

// benchRepeats is the number of repetitions per lifecycle scenario. The
// handover asks for at least five for a practical smoke benchmark, reported
// as a median with its range rather than as a single number.
const benchRepeats = 5

// sample is one scenario's measurements.
type sample struct {
	Name   string
	Note   string
	Values []time.Duration
}

func (s *sample) add(d time.Duration) { s.Values = append(s.Values, d) }

func (s *sample) stats() (median, min, max time.Duration) {
	if len(s.Values) == 0 {
		return 0, 0, 0
	}
	v := append([]time.Duration(nil), s.Values...)
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return v[len(v)/2], v[0], v[len(v)-1]
}

// benchRun times fn once and records it.
func benchRun(t *testing.T, s *sample, fn func()) {
	t.Helper()
	start := time.Now()
	fn()
	s.add(time.Since(start))
}

// TestBenchmarkSmith measures the sandbox lifecycle and two fixed workloads
// against the development daemon and writes a report. It is opt-in: the
// normal integration group must stay a correctness suite, and a benchmark
// run under the race detector would measure the instrumentation instead of
// the system. Run it with `task bench`.
func TestBenchmarkSmith(t *testing.T) {
	if os.Getenv("SMITH_BENCH") != "1" {
		t.Skip("set SMITH_BENCH=1 to run the benchmark (task bench)")
	}
	h := newHarness(t)
	var samples []*sample
	add := func(name, note string) *sample {
		s := &sample{Name: name, Note: note}
		samples = append(samples, s)
		return s
	}

	create := add("create", "registry entry, identity and volumes; no runtime")
	coldStart := add("start (cold)", "provision plus first agent start on existing volumes")
	stop := add("stop", "cooperative agent stop, runtime stop, access down")
	warmResume := add("resume (warm)", "start of a stopped sandbox; the same conversation continues")
	execRT := add("exec round trip", "one `/bin/true` through the backend executor")
	export := add("export", "archive of a stopped sandbox's volumes through the offline helper")

	// Lifecycle: a fresh sandbox per repetition, so a cold start is measured
	// against volumes that were just created and never started.
	for i := 0; i < benchRepeats; i++ {
		name := fmt.Sprintf("bench-%d", i)
		var created, started, stopped sandbox.SandboxInfo
		benchRun(t, create, func() {
			h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: name, Adapter: "fake"}, &created)
		})
		benchRun(t, coldStart, func() {
			h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: name}, &started)
		})
		// A round trip on a live runtime, measured away from the lifecycle
		// operations so that it is not charged with their setup.
		for j := 0; j < 10; j++ {
			benchRun(t, execRT, func() {
				if _, code := h.exec(started, "/bin/true"); code != 0 {
					t.Fatalf("exec round trip failed with %d", code)
				}
			})
		}
		benchRun(t, stop, func() {
			h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: name}, &stopped)
		})
		var res controlapi.ExportResult
		benchRun(t, export, func() {
			h.mustCall(controlapi.MethodSandboxExport, controlapi.ExportParams{Name: name}, &res)
		})
		var resumed sandbox.SandboxInfo
		benchRun(t, warmResume, func() {
			h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: name}, &resumed)
		})
		if resumed.Agent.NativeSessionID != started.Agent.NativeSessionID {
			t.Fatalf("the warm resume started a new conversation: %s != %s",
				resumed.Agent.NativeSessionID, started.Agent.NativeSessionID)
		}
		h.mustCall(controlapi.MethodSandboxStop, controlapi.NameParams{Name: name}, &stopped)
		var destroyed sandbox.DestroyResult
		h.mustCall(controlapi.MethodSandboxDestroy, controlapi.DestroyParams{Name: name, Purge: true, Confirm: created.Sandbox.ID}, &destroyed)
	}

	// Three fixed workloads, each run in the container and on the host. They
	// are small, self-contained, need no network and touch nothing outside
	// the sandbox's volumes and the test's own temporary directory.
	//
	// The CPU fixture is a single coreutils process on both sides, so it
	// compares the sandbox rather than the shell. The shell loop fixture is
	// reported separately precisely because `/bin/sh` is a different
	// implementation in the image than on this host; the filesystem fixture
	// is driven by that same loop, so it must be read against it.
	cpuScript := "head -c 67108864 /dev/zero | sha256sum > /dev/null"
	loopScript := "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done"
	fsScript := "d=%s; mkdir -p $d; i=0; while [ $i -lt 2000 ]; do echo x > $d/f$i; i=$((i+1)); done; " +
		"cat $d/f1999 > /dev/null; rm -rf $d"

	cpuIn := add("sha256 64 MiB (sandbox)", "one coreutils process; the image ships uutils coreutils")
	cpuHost := add("sha256 64 MiB (host)", "the same command under the host coreutils")
	loopIn := add("shell loop (sandbox)", "200k `/bin/sh` loop iterations; measures the shell, not the sandbox")
	loopHost := add("shell loop (host)", "the same loop under the host `/bin/sh`")
	fsIn := add("fs fixture (sandbox)", "2000 small files written and removed on the workspace volume, shell-driven")
	fsHost := add("fs fixture (host)", "the same files in a host temp directory")

	var benchCreated, benchSandbox sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxCreate, sandbox.CreateRequest{Name: "bench-work", Adapter: "fake"}, &benchCreated)
	h.mustCall(controlapi.MethodSandboxStart, controlapi.StartParams{Name: "bench-work"}, &benchSandbox)
	hostDir := t.TempDir()
	inSandbox := func(s *sample, script string) {
		benchRun(t, s, func() {
			if out, code := h.exec(benchSandbox, "/bin/sh", "-c", script); code != 0 {
				t.Fatalf("fixture in sandbox: %s", out)
			}
		})
	}
	for i := 0; i < benchRepeats; i++ {
		inSandbox(cpuIn, cpuScript)
		benchRun(t, cpuHost, func() { runHostShell(t, cpuScript) })
		inSandbox(loopIn, loopScript)
		benchRun(t, loopHost, func() { runHostShell(t, loopScript) })
		inSandbox(fsIn, fmt.Sprintf(fsScript, "/workspace/bench"))
		benchRun(t, fsHost, func() { runHostShell(t, fmt.Sprintf(fsScript, filepath.Join(hostDir, "bench"))) })
	}

	report := benchReport(t, h, samples)
	out := os.Getenv("SMITH_BENCH_OUT")
	if out == "" {
		out = filepath.Join(repoRoot(t), "docs", "observations", "benchmarks.md")
	}
	if err := os.WriteFile(out, []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("benchmark report written to %s\n%s", out, report)
}

// runHostShell runs one fixture on the host. It only ever touches the
// directory the test owns.
func runHostShell(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("host fixture: %v: %s", err, out)
	}
}

// benchReport renders the measurements with the environment they were taken
// in. Without the environment a number means nothing on another host.
func benchReport(t *testing.T, h *harness, samples []*sample) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("# Benchmark report\n\n")
	b.WriteString("Generated by `task bench` (`TestBenchmarkSmith`). Do not edit by hand: every run rewrites the file.\n\n")
	b.WriteString("## Environment\n\n")
	b.WriteString(benchEnvTable(t, h))
	b.WriteString("\n## Results\n\n")
	fmt.Fprintf(&b, "%d repetitions for the lifecycle scenarios, %d for the exec round trip. The table shows the median and the range.\n\n", benchRepeats, benchRepeats*10)
	b.WriteString("| Scenario | Median | Min | Max | Samples | What it measures |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, s := range samples {
		med, mn, mx := s.stats()
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s |\n",
			s.Name, benchDur(med), benchDur(mn), benchDur(mx), len(s.Values), s.Note)
	}
	b.WriteString("\n## How to read this\n\n")
	b.WriteString(strings.Join([]string{
		"- Every measurement in the session includes one exec round trip (its own row in the table), so every `(sandbox)` row carries that much fixed cost.",
		"- The lifecycle numbers are mostly daemon round trips and volume preparation; `stop` is the largest because it carries the cooperative agent shutdown with its poll interval, not container cost.",
		"- The workload rows do not measure sandbox overhead but the userland each side has. The image ships a different `/bin/sh` and a different coreutils implementation than the host (see the environment table), and that is the dominant difference in the `sha256`, `shell loop` and `fs fixture` rows.",
		"- So these rows read as \"what a user gets when they run that command in a session\", not as the cost of isolation. The cost of isolation needs the same binary on both sides, which this report does not have yet.",
	}, "\n"))
	b.WriteString("\n")
	b.WriteString("\n## What this report does not measure\n\n")
	b.WriteString(strings.Join([]string{
		"- The first image pull, the first VS Code server install and the first model response: that is not runtime boot overhead and is measured separately.",
		"- A real build, dependency install, database and headless browser: these need a fixture repository and a T2 environment.",
		"- Parallel sessions (1/2/4) and aggregate throughput under contention for resources.",
		"- Remote measurements (SSH handshake, native and fallback Herdr attach, VS Code cold/warm open), because the gateway waits for batch 2.",
		"- The host page cache is not dropped; cold measurements are cold only with respect to Smith's volumes, not the kernel cache.",
	}, "\n"))
	b.WriteString("\n")
	return b.String()
}

// benchEnvTable records what has to be known to read the numbers.
func benchEnvTable(t *testing.T, h *harness) string {
	t.Helper()
	caps, err := h.be.Probe(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := [][2]string{
		{"date", time.Now().UTC().Format(time.RFC3339)},
		{"kernel", hostFact("uname", "-sr")},
		{"cpu", fmt.Sprintf("%d logical cores (GOMAXPROCS %d)", runtime.NumCPU(), runtime.GOMAXPROCS(0))},
		{"go", runtime.Version()},
		{"backend", caps.Backend + " " + caps.ServerVersion + " (API " + caps.APIVersion + ")"},
		{"rootless", fmt.Sprintf("%t, daemon uid %d", caps.Rootless, caps.DaemonUID)},
		{"storage driver", caps.StorageDriver},
		{"cgroup", fmt.Sprintf("v%d, driver %s", caps.CgroupVersion, caps.CgroupDriver)},
		{"image", headlessTag},
		{"host /bin/sh", hostFact("readlink", "-f", "/bin/sh")},
		{"sandbox /bin/sh", sandboxFact(t, h, "/bin/readlink", "-f", "/bin/sh")},
		{"host coreutils", firstLine(hostFact("sha256sum", "--version"))},
		{"sandbox coreutils", firstLine(sandboxFact(t, h, "/usr/bin/sha256sum", "--version"))},
		{"profile", "container-headless, network no-egress, fake agent"},
		{"limits", "memory_max 2 GiB, pids_max 256"},
	}
	var b strings.Builder
	b.WriteString("| Item | Value |\n| --- | --- |\n")
	for _, r := range rows {
		b.WriteString("| " + r[0] + " | " + r[1] + " |\n")
	}
	return b.String()
}

// sandboxFact runs a read-only command in the benchmark sandbox so that the
// report can name the userland the image actually ships.
func sandboxFact(t *testing.T, h *harness, argv ...string) string {
	t.Helper()
	var info sandbox.SandboxInfo
	h.mustCall(controlapi.MethodSandboxInspect, controlapi.NameParams{Name: "bench-work"}, &info)
	out, code := h.exec(info, argv...)
	if code != 0 {
		return "unknown"
	}
	return out
}

// firstLine keeps a --version banner to one table cell.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// hostFact runs a read-only host command for the environment table.
func hostFact(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

// benchDur renders a duration with a fixed unit so the columns line up.
func benchDur(d time.Duration) string {
	switch {
	case d >= time.Second:
		return fmt.Sprintf("%.2f s", d.Seconds())
	case d >= time.Millisecond:
		return fmt.Sprintf("%.1f ms", float64(d)/float64(time.Millisecond))
	default:
		return fmt.Sprintf("%.0f us", float64(d)/float64(time.Microsecond))
	}
}
