package daemontest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/darkodemic/smith/internal/herdrmachines"
)

// FakeHerdr is an in-memory Herdr catalog behind the `herdr machine`
// commands the machine sync runs, so that no test reaches the Herdr of the
// person running it. An add checks that the target resolves through the
// managed ssh_config under the harness home, the way Herdr resolves it.
type FakeHerdr struct {
	// Version is the version the fake reports.
	Version string

	mu       sync.Mutex
	home     string
	next     int
	profiles []herdrmachines.Profile
	calls    []string
}

// NewFakeHerdr returns a fake Herdr for the harness and writes the Include
// of the managed ssh_config into the home's ~/.ssh/config, which the sync
// requires.
func (h *Harness) NewFakeHerdr(t *testing.T, seed ...herdrmachines.Profile) *FakeHerdr {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the Herdr machines belong to the operator's account; the sync refuses root")
	}
	conf := "Include ~/.ssh/smith.conf\n\nHost *\n    ServerAliveInterval 30\n"
	if err := os.WriteFile(filepath.Join(h.Home, ".ssh", "config"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return &FakeHerdr{Version: "0.0.0-test", home: h.Home, profiles: seed}
}

// CLI is the finder a sync takes (machines.Env.Herdr).
func (f *FakeHerdr) CLI() (herdrmachines.CLI, string, bool) {
	return herdrmachines.CLI{Path: "herdr", Run: f.run}, f.Version, true
}

func (f *FakeHerdr) run(_ context.Context, argv []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(argv[1:], " "))
	args := argv[2:]
	switch args[0] {
	case "list":
		return json.Marshal(f.profiles)
	case "add":
		target, label := args[1], args[3]
		conf, _ := os.ReadFile(filepath.Join(f.home, ".ssh", "smith.conf"))
		if !strings.Contains(string(conf), "Host "+target+"\n") {
			return nil, errors.New("ssh: Could not resolve hostname " + target)
		}
		f.next++
		f.profiles = append(f.profiles, herdrmachines.Profile{ID: fmt.Sprintf("id%d", f.next), Label: label, Target: target, Session: args[5], Enabled: true})
		return nil, nil
	case "enable", "disable", "remove":
		for i, p := range f.profiles {
			if p.ID != args[1] {
				continue
			}
			switch args[0] {
			case "enable":
				f.profiles[i].Enabled = true
			case "disable":
				f.profiles[i].Enabled = false
			case "remove":
				f.profiles = append(f.profiles[:i], f.profiles[i+1:]...)
			}
			return nil, nil
		}
		return nil, errors.New("machine profile " + args[1] + " was not found")
	}
	return nil, errors.New("unexpected herdr call " + strings.Join(argv, " "))
}

// State is "target=label:enabled|disabled" of every profile, sorted.
func (f *FakeHerdr) State() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.profiles {
		s := "disabled"
		if p.Enabled {
			s = "enabled"
		}
		out = append(out, p.Target+"="+p.Label+":"+s)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}
