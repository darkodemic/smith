package imagerefresh

import (
	"strings"
	"testing"
	"time"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
)

const testLock = `schema_version: 1
components:
  herdr:
    version: 0.9.5
    endpoint_generation: 1
    refresh: {follow: latest, min_age: 24h}
  herdr-core:
    version: 0.1.21
    generation: 1
    refresh: {follow: latest, min_age: 24h}
  claude-code:
    version: 2.1.296
    refresh: {follow: latest, channel: stable}
  codex-cli:
    version: 0.153.4
    refresh: {follow: latest, min_age: 48h}
  gh:
    version: 2.100.0
`

func parseLock(t *testing.T, s string) *imagelock.Lock {
	t.Helper()
	l, err := imagelock.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPoliciesTakeTheLockDefaults(t *testing.T) {
	got, err := Policies(parseLock(t, testLock), config.Default().ImageRefresh)
	if err != nil {
		t.Fatal(err)
	}
	want := []Policy{
		{Component: ClaudeCode, Floor: "2.1.296", Follow: true, Channel: "stable"},
		{Component: CodexCLI, Floor: "0.153.4", Follow: true, MinAge: 48 * time.Hour},
		{Component: Herdr, Floor: "0.9.5", Follow: true, MinAge: 24 * time.Hour, EndpointGeneration: 1},
		{Component: HerdrCore, Floor: "0.1.21", Follow: true, MinAge: 24 * time.Hour, Generation: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("policies = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("policy %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// TestPoliciesLetTheOperatorNarrowButNotWiden pins ADR-0027 D2.1: the
// configuration picks a channel, stops a component or changes its minimum
// age, but cannot make an exactly pinned component move.
func TestPoliciesLetTheOperatorNarrowButNotWiden(t *testing.T) {
	cfg := config.ImageRefresh{Components: map[string]config.ImageRefreshComponent{
		ClaudeCode: {Channel: "latest"},
		CodexCLI:   {Follow: "none"},
		Herdr:      {MinAge: "0s"},
	}}
	got, err := Policies(parseLock(t, testLock), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Channel != "latest" || !got[0].Configured || got[1].Follow || got[2].MinAge != 0 {
		t.Fatalf("operator choices not applied: %+v", got)
	}
	refused := map[string]config.ImageRefreshComponent{
		"gh":       {Follow: "latest"},
		ClaudeCode: {Channel: "nightly"},
		Herdr:      {Channel: "stable"},
		CodexCLI:   {MinAge: "-1h"},
	}
	for name, choice := range refused {
		_, err := Policies(parseLock(t, testLock), config.ImageRefresh{Components: map[string]config.ImageRefreshComponent{name: choice}})
		if err == nil || !strings.Contains(err.Error(), "image_refresh.components."+name) {
			t.Errorf("%s %+v: want a refusal naming the field, got %v", name, choice, err)
		}
	}
	frozen := strings.Replace(testLock, "refresh: {follow: latest, min_age: 48h}", "refresh: {follow: none}", 1)
	_, err = Policies(parseLock(t, frozen), config.ImageRefresh{Components: map[string]config.ImageRefreshComponent{CodexCLI: {Follow: "latest"}}})
	if err == nil || !strings.Contains(err.Error(), "does not let it move") {
		t.Fatalf("a lock that keeps a component on its pin must win: %v", err)
	}
}

func TestPoliciesRefuseALockTheyCannotHonour(t *testing.T) {
	cases := map[string]string{
		"unknown component":        testLock + "  mise:\n    version: 2026.9.1\n    refresh: {follow: latest}\n",
		"herdr without generation": strings.Replace(testLock, "    endpoint_generation: 1\n", "", 1),
		"core without generation":  strings.Replace(testLock, "    generation: 1\n", "", 1),
		"claude without channel":   strings.Replace(testLock, ", channel: stable", "", 1),
		"bad follow":               strings.Replace(testLock, "{follow: latest, min_age: 48h}", "{follow: minor}", 1),
	}
	for name, lock := range cases {
		if _, err := Policies(parseLock(t, lock), config.ImageRefresh{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAcceptableKeepsTheFloorAndTheMajor(t *testing.T) {
	p := Policy{Floor: "0.153.4"}
	for v, want := range map[string]bool{
		"0.153.4": true, "0.163.0": true, "v0.163.0": true, "0.153.3": false,
		"1.0.0": false, "0.164.0-alpha.1": false, "junk": false, "": false,
	} {
		if got := p.Acceptable(v); got != want {
			t.Errorf("Acceptable(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestRepositoryLockHasAValidPolicy(t *testing.T) {
	lock, err := imagelock.Load("../../images/versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Policies(lock, config.Default().ImageRefresh)
	if err != nil || len(got) != 4 {
		t.Fatalf("repository lock policies = %+v %v", got, err)
	}
}
