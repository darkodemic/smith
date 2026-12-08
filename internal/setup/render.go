package setup

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/darkodemic/smith/internal/access"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/paths"
)

// WriteText renders the plan for human review.
func WriteText(w io.Writer, p *Plan) {
	if p.Kind == PlanUninstall {
		fmt.Fprintf(w, "Smith uninstall plan for host %s (%s)\n", p.HostID, p.Family)
		fmt.Fprintf(w, "plan hash: %s\n", p.Hash())
		purge := false
		if p.Uninstall != nil {
			purge = p.Uninstall.PurgeData
		}
		if purge {
			fmt.Fprintf(w, "sandbox data: DELETED at the end (volumes, images, registry, identities, secret store, configuration)\n")
		} else {
			fmt.Fprintf(w, "sandbox data: kept (run again with --purge-data yes to delete it)\n")
		}
	} else {
		fmt.Fprintf(w, "Smith setup plan for host %s (%s)\n", p.HostID, p.Family)
		fmt.Fprintf(w, "plan hash: %s\n", p.Hash())
		fmt.Fprintf(w, "install mode: %s\n", describeMode(p.Mode))
		fmt.Fprintf(w, "remote access: %v", p.Answers.RemoteAccess)
		if p.Answers.RemoteAccess {
			fmt.Fprintf(w, " via interface %s, gateway host %s", p.Answers.Interface, p.Answers.GatewayHost)
		}
		fmt.Fprintf(w, "\nadapters: %s; herdr client: %v\n", strings.Join(p.Answers.Adapters, ", "), p.Answers.InstallHerdr)
	}
	fmt.Fprintf(w, "accounts: ")
	first := true
	for _, name := range sortedAccountNames(p.Allocation.Accounts) {
		if !first {
			fmt.Fprint(w, ", ")
		}
		first = false
		ids := p.Allocation.Accounts[name]
		fmt.Fprintf(w, "%s=%d", name, ids.UID)
	}
	fmt.Fprintf(w, "\nsubuid/subgid: %d-%d\n", p.Allocation.SubUID.Start, p.Allocation.SubUID.End())
	for i, s := range p.Steps {
		root := "root"
		if !s.RequiresRoot {
			root = "operator"
		}
		fmt.Fprintf(w, "\n%2d. %s [%s] (%s)", i+1, s.Title, s.ID, root)
		if len(s.DependsOn) > 0 {
			fmt.Fprintf(w, " after %s", strings.Join(s.DependsOn, ", "))
		}
		fmt.Fprintln(w)
		for _, line := range wrap(s.Description, 88) {
			fmt.Fprintf(w, "    %s\n", line)
		}
		for _, d := range s.Downloads {
			fmt.Fprintf(w, "    download %s\n      sha256 %s -> %s\n", d.URL, d.SHA256, d.Dest)
		}
		for _, f := range s.Files {
			fmt.Fprintf(w, "    write %s (mode %04o, %s:%s, %d bytes)\n", f.Path, f.Mode, f.Owner, f.Group, len(f.Content))
		}
		for _, c := range s.Commands {
			fmt.Fprintf(w, "    $ %s\n", shellQuote(c))
		}
		if len(s.Rollback) > 0 {
			fmt.Fprintf(w, "    rollback:\n")
			for _, c := range s.Rollback {
				fmt.Fprintf(w, "      $ %s\n", shellQuote(c))
			}
		}
	}
	for _, s := range p.Steps {
		for _, c := range s.Commands {
			if isPrimitive(c) {
				fmt.Fprintf(w, "\nCommands starting with @ are guarded primitives the applier runs in Go, without a shell: they act only when their condition holds and say so otherwise.\n")
				goto legendDone
			}
		}
	}
legendDone:
	if len(p.Notes) > 0 {
		fmt.Fprintf(w, "\nnotes:\n")
		for _, n := range p.Notes {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
	if len(p.Blockers) > 0 {
		fmt.Fprintf(w, "\nblockers (apply is refused until resolved):\n")
		for _, b := range p.Blockers {
			fmt.Fprintf(w, "  - %s\n", b)
		}
	}
	// The command names this binary by its absolute path on purpose. A bare
	// `sudo smith` resolves through sudo's secure_path to whatever is
	// installed in the system binary directory, which on a host being
	// upgraded is an older build; it derives the plan differently, so its
	// hash can never match the one printed here and the apply is refused.
	self := SelfCommand()
	if p.Kind == PlanUninstall {
		purge := "no"
		if p.Uninstall != nil && p.Uninstall.PurgeData {
			purge = "yes"
		}
		fmt.Fprintf(w, "\nTo apply as root: sudo %s uninstall --apply --approved %s   (data decision: --purge-data %s)\n", self, p.Hash(), purge)
		return
	}
	fmt.Fprintf(w, "\nTo apply as root: sudo %s install --apply --approved %s\n", self, p.Hash())
}

// describeMode says in one line what an install mode means for the plan.
func describeMode(mode string) string {
	switch mode {
	case paths.ModePackage:
		return "package (the binaries and static unit files come from the package; setup writes the host drop-ins and the rest of the host state)"
	case "":
		return paths.ModeTarball + " (setup installs the binaries and writes the unit files and their host drop-ins)"
	default:
		return mode + " (setup installs the binaries and writes the unit files and their host drop-ins)"
	}
}

// SelfCommand is how to invoke the running smith again, as an absolute path
// when one is knowable. Plans are reviewed by the operator and applied by
// root, and the two must be the same build.
func SelfCommand() string {
	exe, err := os.Executable()
	if err != nil {
		return "smith"
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe
}

// WriteJSON renders the plan and its hash as JSON.
func WriteJSON(w io.Writer, p *Plan) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(struct {
		Hash string `json:"hash"`
		Plan *Plan  `json:"plan"`
	}{Hash: p.Hash(), Plan: p})
}

// WriteDiff renders a unified diff for every file the plan writes, against
// the content readFile returns for that path (a read error means "new file").
func WriteDiff(w io.Writer, p *Plan, readFile func(string) ([]byte, error)) {
	for _, s := range p.Steps {
		for _, f := range s.Files {
			var current string
			exists := false
			if data, err := readFile(f.Path); err == nil {
				current = string(data)
				exists = true
			}
			if current == f.Content {
				fmt.Fprintf(w, "# %s: unchanged\n", f.Path)
				continue
			}
			from := "/dev/null"
			if exists {
				from = "a" + f.Path
			}
			fmt.Fprintf(w, "--- %s\n+++ b%s\n", from, f.Path)
			for _, line := range UnifiedDiff(current, f.Content, 3) {
				fmt.Fprintln(w, line)
			}
		}
	}
}

// shellQuote renders argv for display only; it is never executed.
func shellQuote(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t\n\"'$`\\*?[]{}()<>|&;#~") {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

func wrap(s string, width int) []string {
	var lines []string
	var cur strings.Builder
	for _, word := range strings.Fields(s) {
		if cur.Len() > 0 && cur.Len()+1+len(word) > width {
			lines = append(lines, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(word)
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}
	return lines
}

func sortedAccountNames(m map[string]AccountIDs) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sortStrings(names)
	return names
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// renderAccessPolicy renders the root-owned policy read by
// smith-authorized-keys: gateway account, operator account when remote
// access is configured, the loopback bind and the exact port pool.
func renderAccessPolicy(cfg *config.Config, remoteAccess bool, libexec string) (string, error) {
	if len(cfg.Access.HostPortPool) != 2 {
		return "", fmt.Errorf("access.host_port_pool must have exactly two entries, got %d", len(cfg.Access.HostPortPool))
	}
	p := access.Policy{GatewayAccount: cfg.Access.GatewayAccount, AllowedHost: cfg.Access.HostBind,
		PortPool: [2]int{cfg.Access.HostPortPool[0], cfg.Access.HostPortPool[1]}, MaxBytes: access.DefaultMaxManifestBytes,
		ManifestPath: filepath.Join(cfg.Runtime.StateDir, "access", "manifest.json")}
	if remoteAccess {
		p.OperatorAccount = cfg.RemoteControl.Account
		p.ControlCommand = filepath.Join(libexec, "smith-control-stdio")
	}
	if err := p.Validate(); err != nil {
		return "", err
	}
	out, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}

// renderControlRelay renders the configuration of smith-control-stdio: the
// request literal, the control socket and the relay limits.
func renderControlRelay(cfg *config.Config) (string, error) {
	sock := strings.TrimPrefix(cfg.Runtime.ControlEndpoint, "unix://")
	if !filepath.IsAbs(sock) {
		return "", fmt.Errorf("runtime.control_endpoint %q is not a unix socket path", cfg.Runtime.ControlEndpoint)
	}
	relay := map[string]any{"request_literal": cfg.RemoteControl.RequestLiteral, "control_socket": sock, "max_line_bytes": 1 << 20, "idle_timeout_seconds": 300}
	out, err := json.MarshalIndent(relay, "", "  ")
	if err != nil {
		return "", err
	}
	return string(out) + "\n", nil
}
