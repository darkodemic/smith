package hostfacts

import (
	"net"
	"strings"
)

var vpnPrefixes = []string{"wg", "tailscale", "tun", "tap", "zt", "wt", "nebula", "utun", "ppp", "nordlynx", "proton"}

var containerPrefixes = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "podman", "lxc", "lxd", "kube", "vxlan", "cali"}

var privateNets = mustParseNets(
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	"fc00::/7",
)

var cgnatNet = mustParseNets("100.64.0.0/10")[0]

var linkLocalNets = mustParseNets("169.254.0.0/16", "fe80::/10")

func mustParseNets(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

func inAny(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// IsPrivateIP reports whether ip belongs to a private range, including the
// carrier-grade NAT range used by tailnets and IPv6 ULA.
func IsPrivateIP(ip net.IP) bool {
	return inAny(ip, privateNets) || cgnatNet.Contains(ip)
}

func hasPrefix(name string, prefixes []string) bool {
	lower := strings.ToLower(name)
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// Classify assigns an interface class from its name, flags and addresses.
// The name decides VPN and container roles; addresses decide LAN versus
// public. A tailnet address in 100.64.0.0/10 marks VPN regardless of name.
func Classify(name string, loopback bool, addrs []*net.IPNet) InterfaceClass {
	if loopback || name == "lo" {
		return ClassLoopback
	}
	if hasPrefix(name, containerPrefixes) {
		return ClassContainer
	}
	if hasPrefix(name, vpnPrefixes) {
		return ClassVPN
	}
	hasPrivate, hasPublic := false, false
	for _, a := range addrs {
		if a == nil || a.IP == nil {
			continue
		}
		ip := a.IP
		switch {
		case ip.IsLoopback(), ip.IsUnspecified(), ip.IsMulticast(), inAny(ip, linkLocalNets):
			continue
		case cgnatNet.Contains(ip):
			return ClassVPN
		case inAny(ip, privateNets):
			hasPrivate = true
		case ip.IsGlobalUnicast():
			hasPublic = true
		}
	}
	switch {
	case hasPublic:
		return ClassPublic
	case hasPrivate:
		return ClassLAN
	default:
		return ClassUnknown
	}
}

// Selectable reports whether an interface may be offered as the private
// network for the gateway. Public and container interfaces never are.
func (i Interface) Selectable() bool {
	return i.Class == ClassVPN || i.Class == ClassLAN
}

// PrimaryPrefix returns the first usable unicast prefix of the interface,
// preferring IPv4, or nil when it has none.
func (i Interface) PrimaryPrefix() *net.IPNet {
	var v6 *net.IPNet
	for _, a := range i.Addrs {
		if a == nil || a.IP == nil || inAny(a.IP, linkLocalNets) || a.IP.IsLoopback() {
			continue
		}
		if a.IP.To4() != nil {
			return a
		}
		if v6 == nil {
			v6 = a
		}
	}
	return v6
}
