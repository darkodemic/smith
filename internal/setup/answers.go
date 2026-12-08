package setup

import (
	"fmt"
	"strings"

	"github.com/darkodemic/smith/internal/hostfacts"
	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// Prompter asks the operator questions. The CLI provides a terminal
// implementation; tests provide scripted answers.
type Prompter interface {
	Confirm(question string, def bool) (bool, error)
	Select(question string, options []string, def int) (int, error)
	Input(question, def string) (string, error)
}

// InterfaceChoices lists selectable interfaces and the default index: the
// single VPN candidate when exactly one exists, otherwise -1 (no default).
func InterfaceChoices(f *hostfacts.Facts) ([]hostfacts.Interface, int) {
	choices := f.SelectableInterfaces()
	vpn := -1
	count := 0
	for i, c := range choices {
		if c.Class == hostfacts.ClassVPN {
			count++
			vpn = i
		}
	}
	if count == 1 {
		return choices, vpn
	}
	return choices, -1
}

// Ask fills the answers interactively, starting from defaults.
func Ask(p Prompter, f *hostfacts.Facts, lock *imagelock.Lock, def Answers) (Answers, error) {
	a := def
	remote, err := p.Confirm("Enable remote access over SSH (gateway, VS Code Remote SSH, remote CLI)? Without it Smith is local-only and host sshd is left alone.", def.RemoteAccess)
	if err != nil {
		return a, err
	}
	a.RemoteAccess = remote
	if remote {
		choices, defIdx := InterfaceChoices(f)
		options := make([]string, 0, len(choices)+1)
		for _, c := range choices {
			addr := "no address"
			if pfx := c.PrimaryPrefix(); pfx != nil {
				addr = pfx.String()
			}
			options = append(options, fmt.Sprintf("%s (%s, %s)", c.Name, c.Class, addr))
		}
		options = append(options, "enter an interface name manually")
		if def.Interface != "" {
			for i, c := range choices {
				if c.Name == def.Interface {
					defIdx = i
				}
			}
		}
		if len(choices) == 0 {
			defIdx = 0
		}
		idx, err := p.Select("Which private network interface carries the gateway? Public interfaces are never offered.", options, defIdx)
		if err != nil {
			return a, err
		}
		if idx >= 0 && idx < len(choices) {
			a.Interface = choices[idx].Name
		} else {
			name, err := p.Input("Interface name", def.Interface)
			if err != nil {
				return a, err
			}
			a.Interface = strings.TrimSpace(name)
		}
		// The host cannot know how clients resolve it (VPN names differ from
		// LAN names), so the operator confirms; the default is the hostname
		// and the chosen interface's address is offered as the alternative.
		question := "Gateway host name or address that clients use to reach this workstation"
		if ifc, ok := f.Interface(a.Interface); ok {
			if pfx := ifc.PrimaryPrefix(); pfx != nil {
				question += fmt.Sprintf(" (interface %s has %s)", ifc.Name, pfx.IP)
			}
		}
		host, err := p.Input(question, def.GatewayHost)
		if err != nil {
			return a, err
		}
		a.GatewayHost = strings.TrimSpace(host)
	}
	// Herdr client (ADR-0004, ADR-0027 D1): an installed client that attaches
	// natively to the image's server needs nothing, so nothing is asked; that
	// is the same version, or any two releases at HerdrRemoteFloor or newer.
	// A missing client is offered the official installer; an incompatible one
	// is offered the exact pinned release, verified against the lock, never
	// `latest` over a good copy.
	a.InstallHerdr, a.HerdrPinned = false, false
	installed := ""
	if t, ok := f.Tools["herdr"]; ok && t.Present {
		installed = t.Version
	}
	pinned := ""
	if lock != nil {
		if c, ok := lock.Components["herdr"]; ok {
			pinned = c.Version
		}
	}
	switch {
	case installed == "":
		herdr, err := p.Confirm("Install the Herdr client for your account using the official installer (you review the script first)?", def.InstallHerdr)
		if err != nil {
			return a, err
		}
		a.InstallHerdr = herdr
	case pinned != "" && HerdrRemoteCompatible(installed, pinned):
		// Attaches to the image's server: no question, the plan notes it.
	default:
		want := pinned
		if want == "" {
			want = "the version pinned in the image lock"
		}
		replace, err := p.Confirm(fmt.Sprintf("herdr %s is installed but cannot attach natively to the image's %s; replace it with the pinned release (SHA-256 verified from the lock)?", installed, want), false)
		if err != nil {
			return a, err
		}
		a.InstallHerdr, a.HerdrPinned = replace, replace && pinned != ""
	}
	adDef := 0
	if len(def.Adapters) == 1 && def.Adapters[0] == "claude" {
		adDef = 1
	} else if len(def.Adapters) == 1 && def.Adapters[0] == "codex" {
		adDef = 2
	}
	idx, err := p.Select("Which agent adapters should the runtime image include?", []string{"claude and codex", "claude only", "codex only"}, adDef)
	if err != nil {
		return a, err
	}
	switch idx {
	case 1:
		a.Adapters = []string{"claude"}
	case 2:
		a.Adapters = []string{"codex"}
	default:
		a.Adapters = []string{"claude", "codex"}
	}
	if err := a.Validate(f); err != nil {
		return a, err
	}
	return a, nil
}

// ParseAdapters parses a comma-separated adapter list.
func ParseAdapters(s string) ([]string, error) {
	if strings.TrimSpace(s) == "" {
		return []string{"claude", "codex"}, nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		known := false
		for _, k := range KnownAdapters {
			if p == k {
				known = true
			}
		}
		if !known {
			return nil, ops.Newf(ops.CategoryInvalidInput, "unknown adapter %q (known: %s)", p, strings.Join(KnownAdapters, ", "))
		}
		out = append(out, p)
	}
	return out, nil
}
