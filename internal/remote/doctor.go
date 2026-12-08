package remote

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
)

// Check statuses, aligned with the host doctor.
const (
	StatusPass = "PASS"
	StatusWarn = "WARN"
	StatusFail = "FAIL"
)

// Check is one remote doctor finding.
type Check struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
	Remediation string `json:"remediation,omitempty"`
}

// Report is the remote doctor result.
type Report struct {
	Remote string  `json:"remote"`
	Checks []Check `json:"checks"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool {
	for _, c := range r.Checks {
		if c.Status == StatusFail {
			return true
		}
	}
	return false
}

// DoctorInputs configure a remote doctor run.
type DoctorInputs struct {
	Name      string
	Remote    Remote
	Transport Transport
	// ClientVersion is compared with the daemon version.
	ClientVersion string
	// Timeout bounds the control round trips.
	Timeout time.Duration
}

// Doctor checks one registered workstation from the device side (handover
// 19): registry sanity, pinned gateway host key, the control channel through
// the operator forced command with each failure told apart, protocol and
// version compatibility, the role the daemon granted, loopback-only sandbox
// endpoints and the pinned host identity. It never changes anything.
func Doctor(ctx context.Context, in DoctorInputs) Report {
	rep := Report{Remote: in.Name}
	add := func(id, title, status, detail, remediation string) {
		rep.Checks = append(rep.Checks, Check{ID: id, Title: title, Status: status, Detail: detail, Remediation: remediation})
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	r := in.Remote
	if err := r.Validate(); err != nil {
		add("registry", "Remote registry entry", StatusFail, err.Error(), "fix the entry with `smith remote add` again")
		return rep
	}
	add("registry", "Remote registry entry", StatusPass, fmt.Sprintf("%s@%s port %d", r.OperatorUser, r.GatewayHost, portOrDefault(r.GatewayPort)), "")

	identity, err := ExpandHome(r.OperatorIdentity)
	if err == nil {
		if st, statErr := os.Stat(identity); statErr != nil {
			add("identity", "Operator identity file", StatusFail, identity+" is missing", "create the operator key (ssh-keygen -t ed25519) and register its public half with `smith access key add --remote-control` on the workstation")
		} else if st.Mode().Perm()&0o077 != 0 {
			add("identity", "Operator identity file", StatusWarn, fmt.Sprintf("%s has mode %04o; ssh refuses group or world readable keys", identity, st.Mode().Perm()), "chmod 600 "+identity)
		} else {
			add("identity", "Operator identity file", StatusPass, identity, "")
		}
	}

	knownHosts, err := ExpandHome(r.KnownHostsFile)
	if err == nil {
		switch data, readErr := os.ReadFile(knownHosts); {
		case readErr != nil:
			add("known-hosts", "Gateway host key pinned", StatusFail, knownHosts+" is unreadable", "run `smith remote sync "+in.Name+"` after verifying the workstation fingerprint out of band")
		case !hasKnownHost(string(data), r.GatewayHost, portOrDefault(r.GatewayPort)):
			add("known-hosts", "Gateway host key pinned", StatusFail, "no entry for "+r.GatewayHost+" in "+knownHosts, "add the workstation host key after verifying its fingerprint out of band; the channel never disables host key checking")
		default:
			add("known-hosts", "Gateway host key pinned", StatusPass, "entry present in "+knownHosts, "")
		}
	}

	tr := in.Transport
	tr.Remote = r
	conn, err := tr.Dial(ctx)
	if err != nil {
		add("transport", "Control channel", StatusFail, err.Error(), ops.Coerce(err).Remediation)
		return rep
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var ping controlapi.PingResult
	pingErr := conn.Client.Call(callCtx, controlapi.MethodPing, nil, &ping, &control.CallOptions{Timeout: timeout})
	if pingErr != nil {
		closeErr := conn.Close()
		if closeErr != nil {
			add("transport", "Control channel", StatusFail, closeErr.Error(), ops.Coerce(closeErr).Remediation)
		} else {
			add("transport", "Control channel", StatusFail, "the relay answered but the daemon call failed: "+pingErr.Error(), ops.Coerce(pingErr).Remediation)
		}
		return rep
	}
	defer func() { _ = conn.Close() }()
	add("transport", "Control channel", StatusPass, fmt.Sprintf("smithd %s over the operator forced command", ping.Version), "")
	if ping.Protocol != control.ProtocolVersion {
		add("protocol", "Control protocol", StatusFail, fmt.Sprintf("daemon speaks protocol %d, this client %d", ping.Protocol, control.ProtocolVersion), "upgrade the older side; the versions must match")
	} else {
		add("protocol", "Control protocol", StatusPass, "version "+strconv.Itoa(ping.Protocol), "")
	}
	if in.ClientVersion != "" && ping.Version != in.ClientVersion {
		add("version", "Client and daemon versions", StatusWarn, fmt.Sprintf("client %s, daemon %s", in.ClientVersion, ping.Version), "upgrade both sides to the same release")
	} else if in.ClientVersion != "" {
		add("version", "Client and daemon versions", StatusPass, ping.Version, "")
	}
	switch control.Role(ping.Role) {
	case control.RoleRemoteOperator:
		add("role", "Remote operator role", StatusPass, "the daemon sees this channel as remote_operator; key management stays local (A37)", "")
	case control.RoleOperator:
		add("role", "Remote operator role", StatusWarn, "the daemon granted the local operator role: the relay runs under the daemon account (development setup without smith-operator)", "run `smith install --apply` with remote access so the relay uses the smith-operator account")
	default:
		add("role", "Remote operator role", StatusFail, "unexpected role "+strconv.Quote(ping.Role), "check the smithd authorizer configuration")
	}

	var desc controlapi.AccessDescribeResult
	if err := conn.Client.Call(callCtx, controlapi.MethodAccessDescribe, nil, &desc, &control.CallOptions{Timeout: timeout}); err != nil {
		add("endpoints", "Sandbox endpoints", StatusFail, "access.describe failed: "+err.Error(), ops.Coerce(err).Remediation)
		return rep
	}
	bad := []string{}
	for _, s := range desc.Sandboxes {
		if s.EndpointHost != "" && !isLoopback(s.EndpointHost) {
			bad = append(bad, s.Name+"="+s.EndpointHost)
		}
	}
	switch {
	case len(bad) > 0:
		add("endpoints", "Sandbox endpoints", StatusFail, "endpoints not bound to loopback: "+strings.Join(bad, ", "), "sandbox endpoints must stay on the workstation loopback behind the gateway; check access.host_bind")
	default:
		add("endpoints", "Sandbox endpoints", StatusPass, fmt.Sprintf("%d sandbox(s), all on loopback behind gateway account %s", len(desc.Sandboxes), desc.GatewayAccount), "")
	}
	switch {
	case r.HostUUID == "":
		add("host-uuid", "Workstation identity pinned", StatusWarn, "the registry has no host uuid for this remote yet", "run `smith remote sync "+in.Name+"` to pin it")
	case desc.HostUUID != r.HostUUID:
		add("host-uuid", "Workstation identity pinned", StatusFail, fmt.Sprintf("registry has %s, the workstation reports %s", r.HostUUID, desc.HostUUID), "a different workstation answers under this name; verify before syncing anything")
	default:
		add("host-uuid", "Workstation identity pinned", StatusPass, desc.HostUUID, "")
	}
	return rep
}

func portOrDefault(p int) int {
	if p == 0 {
		return 22
	}
	return p
}

// hasKnownHost reports whether a known_hosts document names the gateway,
// either plainly (port 22) or in the [host]:port form. Hashed entries cannot
// be recognised and count as missing, which is the conservative answer.
func hasKnownHost(data, host string, port int) bool {
	want := []string{host}
	if port != 22 {
		want = []string{fmt.Sprintf("[%s]:%d", host, port)}
	}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		for _, name := range strings.Split(fields[0], ",") {
			for _, w := range want {
				if strings.EqualFold(name, w) {
					return true
				}
			}
		}
	}
	return false
}

func isLoopback(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
