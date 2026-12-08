package setup

import (
	"path/filepath"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/paths"
)

// SystemUnits are the system units Smith runs, in the order setup enables
// them. smith-ingress@.service is deliberately absent: the per-sandbox relay
// is started by smithd (ADR-0008 has not moved it into a unit of its own).
var SystemUnits = []string{"smithd.service", "smith-egress.service", "smith-nft.service"}

// HostDropInName is the file name of the host drop-in under <unit>.d/. The
// 50- prefix leaves room for an administrator's own drop-ins on either side.
const HostDropInName = "50-smith-host.conf"

// TarballDaemonPath is where a tarball install puts the daemon. It is a
// literal on purpose, not paths.Bindir: a package build uses it to notice a
// tarball install that was never removed, and would find itself if it asked
// its own paths.
const TarballDaemonPath = "/usr/local/bin/smithd"

// HostValues are the values of a unit that depend on the host (ADR-0017 D1):
// the runtime uid allocated by setup and the proxy port from the
// configuration. Everything else in a unit is an artifact of the code and
// lives in the static part.
type HostValues struct {
	RuntimeUID int
	ProxyPort  int
	// VMBackend is backends.qemu.enabled: the daemon then dials AF_VSOCK,
	// which the static unit's address family list does not allow.
	VMBackend bool
}

// hostDropInTemplates maps a unit to the template of its host drop-in. A unit
// without an entry has no host value and gets no drop-in: smith-nft.service
// runs nft on a fixed ruleset path in both modes.
var hostDropInTemplates = map[string]string{
	"smithd.service":       "smithd-host.conf",
	"smith-egress.service": "smith-egress-host.conf",
}

// StaticUnitPath is where the static unit file lives: paths.Unitdir, which is
// /etc/systemd/system for a tarball install (setup writes it) and
// /usr/lib/systemd/system for a package (the package owns it).
func StaticUnitPath(unit string) string {
	return filepath.Join(paths.Unitdir, unit)
}

// HostDropInPath is where setup writes the host drop-in in both modes. It is
// under Sysconfdir, never under the package's unit directory, so a package
// upgrade cannot touch it and uninstall can remove it.
func HostDropInPath(unit string) string {
	return filepath.Join(paths.Sysconfdir, "systemd", "system", unit+".d", HostDropInName)
}

// staticUnitData are the only values a static unit is rendered with: the
// binary directory baked into this build and the code's default proxy port,
// which makes the egress unit complete on its own. Nothing here comes from
// the host.
func staticUnitData() map[string]any {
	return map[string]any{
		"Bindir":           paths.Bindir,
		"DefaultProxyPort": config.Default().Egress.ProxyPort,
	}
}

// StaticUnit renders the static part of a system unit: build-time values only,
// no host value. It is the file the package ships and the file setup writes
// in tarball mode.
func StaticUnit(unit string) (string, error) {
	return renderTemplate(unit, staticUnitData())
}

// RenderStaticUnits renders every static unit for the package build
// (`task units`). The result is keyed by unit file name.
func RenderStaticUnits() (map[string]string, error) {
	out := make(map[string]string, len(SystemUnits))
	for _, unit := range SystemUnits {
		content, err := StaticUnit(unit)
		if err != nil {
			return nil, err
		}
		out[unit] = content
	}
	return out, nil
}

// HostDropIn renders the host drop-in of a unit. It returns "" for a unit that
// has no host value. The drop-in only adds to the static unit: After=, Wants=,
// Environment=, ReadWritePaths= and RestrictAddressFamilies= are list
// settings systemd merges, and the
// egress listen address is an Environment= variable the static ExecStart
// expands, so no drop-in ever has to reset and restate an ExecStart= line.
func HostDropIn(unit string, hv HostValues) (string, error) {
	tmpl, ok := hostDropInTemplates[unit]
	if !ok {
		return "", nil
	}
	return renderTemplate(tmpl, map[string]any{
		"RuntimeUID": hv.RuntimeUID,
		"ProxyPort":  hv.ProxyPort,
		"VMBackend":  hv.VMBackend,
		"StaticPath": StaticUnitPath(unit),
	})
}
