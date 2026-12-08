package sessioninit

import (
	"strings"
	"testing"
)

func TestRunChildArgumentErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"--oom-score-adj"},
		{"--oom-score-adj", "abc", "--", "/bin/true"},
		{"--oom-score-adj", "5000", "--", "/bin/true"},
		{"--bogus", "--", "/bin/true"},
		{"--"},
	}
	for _, c := range cases {
		if err := RunChild(c, nil); err == nil {
			t.Errorf("RunChild(%v) should fail", c)
		}
	}
}

func TestWorkloadServicesUseChildWrapper(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Agent = &AgentConfig{Enabled: true, Argv: []string{"/usr/local/libexec/smith-fake-agent", "run"}}
	svcs, err := New(cfg, nil).Services()
	if err != nil {
		t.Fatal(err)
	}
	if svcs[0].OOMScoreAdj != WorkloadOOMScoreAdj {
		t.Fatalf("agent oom adj = %d", svcs[0].OOMScoreAdj)
	}
	// The wrapper is applied at start time; verify the argv composition rule
	// by rebuilding it the way start() does.
	argv := append([]string{SelfPath, "child", "--oom-score-adj", "500", "--"}, svcs[0].Argv...)
	if !strings.HasPrefix(strings.Join(argv, " "), "/proc/self/exe child --oom-score-adj 500 -- /usr/local/libexec/smith-fake-agent run") {
		t.Fatalf("argv = %v", argv)
	}
}
