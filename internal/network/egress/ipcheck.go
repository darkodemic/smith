package egress

import (
	"net"
	"net/netip"
)

// denyRange is an address range that a sandbox must never reach through the
// proxy, with the reason code recorded in the audit log.
type denyRange struct {
	prefix netip.Prefix
	reason string
}

// denyRanges covers everything that is not a public unicast address. The
// list is deliberately broader than the three RFC1918 blocks (handover 19).
var denyRanges = []denyRange{
	{netip.MustParsePrefix("0.0.0.0/8"), "this-network"},
	{netip.MustParsePrefix("10.0.0.0/8"), "rfc1918"},
	{netip.MustParsePrefix("100.64.0.0/10"), "cgnat"},
	{netip.MustParsePrefix("127.0.0.0/8"), "loopback"},
	{netip.MustParsePrefix("169.254.0.0/16"), "link-local"},
	{netip.MustParsePrefix("172.16.0.0/12"), "rfc1918"},
	{netip.MustParsePrefix("192.0.0.0/24"), "ietf-protocol"},
	{netip.MustParsePrefix("192.0.2.0/24"), "documentation"},
	{netip.MustParsePrefix("192.88.99.0/24"), "6to4-relay"},
	{netip.MustParsePrefix("192.168.0.0/16"), "rfc1918"},
	{netip.MustParsePrefix("198.18.0.0/15"), "benchmarking"},
	{netip.MustParsePrefix("198.51.100.0/24"), "documentation"},
	{netip.MustParsePrefix("203.0.113.0/24"), "documentation"},
	{netip.MustParsePrefix("224.0.0.0/4"), "multicast"},
	{netip.MustParsePrefix("240.0.0.0/4"), "reserved"},
	{netip.MustParsePrefix("::/128"), "unspecified"},
	{netip.MustParsePrefix("::1/128"), "loopback"},
	{netip.MustParsePrefix("::/96"), "ipv4-compatible"},
	{netip.MustParsePrefix("64:ff9b::/96"), "nat64"},
	{netip.MustParsePrefix("64:ff9b:1::/48"), "nat64-local"},
	{netip.MustParsePrefix("100::/64"), "discard"},
	{netip.MustParsePrefix("2001:2::/48"), "benchmarking"},
	{netip.MustParsePrefix("2001:4:112::/48"), "as112"},
	{netip.MustParsePrefix("2001:10::/28"), "orchid"},
	{netip.MustParsePrefix("2001:20::/28"), "orchid"},
	{netip.MustParsePrefix("2001:db8::/32"), "documentation"},
	{netip.MustParsePrefix("2002::/16"), "6to4"},
	{netip.MustParsePrefix("fc00::/7"), "ula"},
	{netip.MustParsePrefix("fe80::/10"), "link-local"},
	{netip.MustParsePrefix("ff00::/8"), "multicast"},
}

// CheckAddr classifies a resolved address. IPv4-mapped IPv6 addresses are
// unmapped first so that ::ffff:10.0.0.1 is judged as 10.0.0.1. Zoned
// addresses are always denied. When allowLoopback is set, loopback addresses
// are permitted; only tests use that switch.
func CheckAddr(ip netip.Addr, extraDeny []netip.Prefix, allowLoopback bool) (reason string, denied bool) {
	return CheckAddrPolicy(ip, extraDeny, allowLoopback, false)
}

// privateReasons are the deny reasons an allow_private entry may override.
var privateReasons = map[string]bool{"rfc1918": true, "cgnat": true, "ula": true}

// CheckAddrPolicy is CheckAddr with the per-entry private exception: when
// allowPrivate is set, addresses in the private ranges are accepted, while
// loopback, link-local, multicast, documentation and reserved ranges are
// still denied, as are operator deny prefixes.
func CheckAddrPolicy(ip netip.Addr, extraDeny []netip.Prefix, allowLoopback, allowPrivate bool) (reason string, denied bool) {
	if ip.Zone() != "" {
		return "zoned", true
	}
	ip = ip.Unmap()
	if !ip.IsValid() {
		return "invalid", true
	}
	if allowLoopback && ip.IsLoopback() {
		return "", false
	}
	for _, r := range denyRanges {
		if r.prefix.Contains(ip) {
			if allowPrivate && privateReasons[r.reason] {
				break
			}
			return r.reason, true
		}
	}
	for _, p := range extraDeny {
		if p.Contains(ip) {
			return "operator-deny", true
		}
	}
	return "", false
}

// ParseDenyPrefixes parses operator-supplied CIDRs.
func ParseDenyPrefixes(cidrs []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return nil, err
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// LocalNetworks are the host's own addresses and the prefixes it is directly
// attached to. The fixed deny list covers private and special-purpose
// ranges, but a LAN numbered from global space (an IPv6 prefix from the
// provider, a public IPv4 block) is just as local: the workstation's own
// services, printers, routers and neighbours on it must not be reachable
// from a sandbox in the public egress mode. Own addresses are denied for
// every entry; on-link prefixes may be opened by an allow_private entry, the
// operator's explicit exception for a gateway on the local network.
type LocalNetworks struct {
	Addrs    []netip.Prefix
	Prefixes []netip.Prefix
}

// HostNetworks reads the local networks from the host's interfaces.
func HostNetworks() (LocalNetworks, error) {
	var out LocalNetworks
	ifaces, err := net.Interfaces()
	if err != nil {
		return out, err
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP == nil {
				continue
			}
			ip, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			ones, _ := ipn.Mask.Size()
			if ip.Is4() && len(ipn.Mask) == net.IPv6len {
				ones -= 96
			}
			out.Addrs = append(out.Addrs, netip.PrefixFrom(ip, ip.BitLen()))
			if pfx, err := ip.Prefix(ones); err == nil {
				out.Prefixes = append(out.Prefixes, pfx)
			}
		}
	}
	return out, nil
}

// Check classifies ip against the local networks: "local-address" for one
// of the host's own addresses, "local-network" for an on-link prefix
// unless allowPrivate opens it.
func (l LocalNetworks) Check(ip netip.Addr, allowPrivate bool) (reason string, denied bool) {
	ip = ip.Unmap()
	for _, a := range l.Addrs {
		if a.Contains(ip) {
			return "local-address", true
		}
	}
	if allowPrivate {
		return "", false
	}
	for _, p := range l.Prefixes {
		if p.Contains(ip) {
			return "local-network", true
		}
	}
	return "", false
}
