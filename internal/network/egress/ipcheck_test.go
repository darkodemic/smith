package egress

import (
	"net/netip"
	"testing"
)

func TestCheckAddrDeniesEveryPrivateRange(t *testing.T) {
	cases := map[string]string{
		"0.1.2.3":                "this-network",
		"10.1.2.3":               "rfc1918",
		"100.64.0.1":             "cgnat",
		"100.127.255.254":        "cgnat",
		"127.0.0.1":              "loopback",
		"127.8.8.8":              "loopback",
		"169.254.169.254":        "link-local",
		"172.16.0.1":             "rfc1918",
		"172.31.255.255":         "rfc1918",
		"192.0.0.9":              "ietf-protocol",
		"192.0.2.1":              "documentation",
		"192.168.1.1":            "rfc1918",
		"198.18.0.1":             "benchmarking",
		"198.19.255.255":         "benchmarking",
		"224.0.0.1":              "multicast",
		"240.0.0.1":              "reserved",
		"255.255.255.255":        "reserved",
		"::":                     "unspecified",
		"::1":                    "loopback",
		"::ffff:10.0.0.1":        "rfc1918",
		"::ffff:127.0.0.1":       "loopback",
		"::ffff:169.254.169.254": "link-local",
		"::10.0.0.1":             "ipv4-compatible",
		"64:ff9b::a00:1":         "nat64",
		"64:ff9b:1::1":           "nat64-local",
		"100::1":                 "discard",
		"2001:db8::1":            "documentation",
		"2002:a00:1::1":          "6to4",
		"fc00::1":                "ula",
		"fd12:3456::1":           "ula",
		"fe80::1":                "link-local",
		"ff02::1":                "multicast",
		"fe80::1%eth0":           "zoned",
	}
	for addr, want := range cases {
		ip := netip.MustParseAddr(addr)
		reason, denied := CheckAddr(ip, nil, false)
		if !denied || reason != want {
			t.Errorf("CheckAddr(%s) = %q,%v; want %q,true", addr, reason, denied, want)
		}
	}
}

func TestCheckAddrAllowsPublic(t *testing.T) {
	for _, addr := range []string{"8.8.8.8", "140.82.112.3", "2606:4700::1111", "::ffff:8.8.8.8", "172.32.0.1", "100.128.0.1", "192.0.3.1"} {
		if reason, denied := CheckAddr(netip.MustParseAddr(addr), nil, false); denied {
			t.Errorf("CheckAddr(%s) denied as %q", addr, reason)
		}
	}
}

func TestCheckAddrExtraDenyAndLoopbackSwitch(t *testing.T) {
	extra, err := ParseDenyPrefixes([]string{"203.0.113.0/24", "2606:4700::/32", "8.8.8.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	if reason, denied := CheckAddr(netip.MustParseAddr("8.8.8.8"), extra, false); !denied || reason != "operator-deny" {
		t.Fatalf("extra deny not applied: %q %v", reason, denied)
	}
	if reason, denied := CheckAddr(netip.MustParseAddr("2606:4700::1111"), extra, false); !denied || reason != "operator-deny" {
		t.Fatalf("extra ipv6 deny not applied: %q %v", reason, denied)
	}
	if _, denied := CheckAddr(netip.MustParseAddr("127.0.0.1"), nil, true); denied {
		t.Fatal("ForTestsAllowLoopback must permit loopback")
	}
	if _, denied := CheckAddr(netip.MustParseAddr("::ffff:127.0.0.1"), nil, true); denied {
		t.Fatal("ForTestsAllowLoopback must permit mapped loopback")
	}
	if _, denied := CheckAddr(netip.MustParseAddr("10.0.0.1"), nil, true); !denied {
		t.Fatal("loopback switch must not open private ranges")
	}
	if _, err := ParseDenyPrefixes([]string{"nope"}); err == nil {
		t.Fatal("ParseDenyPrefixes must reject garbage")
	}
}

func TestCheckAddrPolicyAllowPrivate(t *testing.T) {
	allowed := []string{"10.1.2.3", "172.16.0.1", "192.168.1.1", "100.64.0.1", "fd12:3456::1"}
	for _, s := range allowed {
		if reason, denied := CheckAddrPolicy(netip.MustParseAddr(s), nil, false, true); denied {
			t.Errorf("%s: allow_private must accept it, got %s", s, reason)
		}
		if _, denied := CheckAddrPolicy(netip.MustParseAddr(s), nil, false, false); !denied {
			t.Errorf("%s: without allow_private it stays denied", s)
		}
	}
	stillDenied := map[string]string{"127.0.0.1": "loopback", "169.254.169.254": "link-local", "224.0.0.1": "multicast", "::1": "loopback", "fe80::1": "link-local", "192.0.2.1": "documentation"}
	for s, want := range stillDenied {
		if reason, denied := CheckAddrPolicy(netip.MustParseAddr(s), nil, false, true); !denied || reason != want {
			t.Errorf("%s: allow_private must not open %s, got %q %v", s, want, reason, denied)
		}
	}
	extra := []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}
	if _, denied := CheckAddrPolicy(netip.MustParseAddr("10.9.1.1"), extra, false, true); !denied {
		t.Fatal("operator deny prefixes win over allow_private")
	}
}
