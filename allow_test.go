package main

import (
	"io"
	"net"
	"strings"
	"testing"
)

func TestParseAllowFlag(t *testing.T) {
	cases := []struct {
		in   string
		want []string // String() of each network, in order
	}{
		{"10.0.0.0/8", []string{"10.0.0.0/8"}},
		{"192.168.40.0/24,127.0.0.1/32", []string{"192.168.40.0/24", "127.0.0.1/32"}},
		// Spaces after the comma are trimmed, and a bare IP is one address.
		{"10.0.0.0/8, 127.0.0.1", []string{"10.0.0.0/8", "127.0.0.1/32"}},
		{"::1", []string{"::1/128"}},
		{"2001:db8::/32", []string{"2001:db8::/32"}},
		// Host bits are dropped: net.ParseCIDR returns the network.
		{"192.168.40.5/24", []string{"192.168.40.0/24"}},
	}
	for _, c := range cases {
		nets, err := parseAllowFlag(c.in)
		if err != nil {
			t.Errorf("parseAllowFlag(%q) error = %v, want none", c.in, err)
			continue
		}
		got := make([]string, len(nets))
		for i, n := range nets {
			got[i] = n.String()
		}
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("parseAllowFlag(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseAllowFlagErrors(t *testing.T) {
	cases := []struct {
		in       string
		mentions string // text the error must contain, so the user sees which entry is wrong
	}{
		{"nope", "nope"},
		{"10.0.0.0/33", "10.0.0.0/33"},
		{"300.1.1.1", "300.1.1.1"},
		// An empty entry is an error, not a silent extra network: a trailing
		// comma usually means something was left out.
		{"10.0.0.0/8,", ""},
		{"10.0.0.0/8,,127.0.0.1", ""},
		{",", ""},
	}
	for _, c := range cases {
		nets, err := parseAllowFlag(c.in)
		if err == nil {
			t.Errorf("parseAllowFlag(%q) = %v, want an error", c.in, nets)
			continue
		}
		if !strings.Contains(err.Error(), c.mentions) {
			t.Errorf("parseAllowFlag(%q) error = %q, want it to mention %q", c.in, err, c.mentions)
		}
	}
}

// mustNets parses CIDRs with net.ParseCIDR directly, so the allowed tests
// don't depend on parseAllowFlag.
func mustNets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	nets := make([]*net.IPNet, len(cidrs))
	for i, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatalf("net.ParseCIDR(%q): %v", c, err)
		}
		nets[i] = n
	}
	return nets
}

func TestAllowed(t *testing.T) {
	// tcp is a client address as Accept reports it; the port doesn't matter.
	tcp := func(ip net.IP) net.Addr { return &net.TCPAddr{IP: ip, Port: 51234} }

	cases := []struct {
		name  string
		allow []string
		addr  net.Addr
		want  bool
	}{
		{"empty list", nil, tcp(net.ParseIP("203.0.113.9")), true},
		{"IPv4 inside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("192.168.40.5").To4()), true},
		{"IPv4 outside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("192.168.41.5").To4()), false},
		// A proxy on 0.0.0.0 sees IPv4 clients in this 16-byte form.
		{"IPv4-mapped inside", []string{"192.168.40.0/24"}, tcp(net.ParseIP("::ffff:192.168.40.5")), true},
		{"second network", []string{"10.0.0.0/8", "127.0.0.1/32"}, tcp(net.ParseIP("127.0.0.1")), true},
		{"IPv6 inside", []string{"::1/128"}, tcp(net.ParseIP("::1")), true},
		{"IPv6 outside", []string{"::1/128"}, tcp(net.ParseIP("::2")), false},
		// Loopback isn't implied: a client using localhost may arrive as ::1.
		{"localhost over IPv6", []string{"127.0.0.1/32"}, tcp(net.ParseIP("::1")), false},
		{"IPv4 vs IPv6-only list", []string{"2001:db8::/32"}, tcp(net.ParseIP("192.168.40.5")), false},
		// Fails closed: no IP to check means refused.
		{"not TCP", []string{"127.0.0.1/32"}, &net.UnixAddr{Name: "/tmp/x", Net: "unix"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := NewProxy(NewLogger(io.Discard))
			p.Allow = mustNets(t, c.allow...)
			if got := p.allowed(c.addr); got != c.want {
				t.Errorf("allowed(%v) with Allow %v = %v, want %v", c.addr, c.allow, got, c.want)
			}
		})
	}
}
