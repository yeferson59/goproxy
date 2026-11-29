package main

import (
	"net"
	"testing"
)

func TestRunsOpen(t *testing.T) {
	cases := []struct {
		name  string
		addr  string // -addr, resolved the way main does it
		auth  string
		allow []string
		want  bool
	}{
		{"IPv4 loopback", "127.0.0.1:8080", "", nil, false},
		{"IPv6 loopback", "[::1]:8080", "", nil, false},
		// What the machine's own host name resolves to in /etc/hosts.
		{"host name loopback", "127.0.1.1:8080", "", nil, false},
		{"mapped loopback", "[::ffff:127.0.0.1]:8080", "", nil, false},
		// Unspecified and missing hosts mean every interface.
		{"IPv4 any", "0.0.0.0:8080", "", nil, true},
		{"IPv6 any", "[::]:8080", "", nil, true},
		{"empty host", ":8080", "", nil, true},
		{"LAN address", "192.168.40.5:8080", "", nil, true},
		// Private isn't loopback: anyone on that network can connect.
		{"private address", "10.0.0.1:8080", "", nil, true},
		{"with auth", "0.0.0.0:8080", "user:pass", nil, false},
		{"with allow", "0.0.0.0:8080", "", []string{"192.168.40.0/24"}, false},
		{"with both", "0.0.0.0:8080", "user:pass", []string{"192.168.40.0/24"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			addr, err := net.ResolveTCPAddr("tcp", c.addr)
			if err != nil {
				t.Fatalf("net.ResolveTCPAddr(%q): %v", c.addr, err)
			}
			if got := runsOpen(addr, c.auth, mustNets(t, c.allow...)); got != c.want {
				t.Errorf("runsOpen(%v, auth %q, allow %v) = %v, want %v", addr, c.auth, c.allow, got, c.want)
			}
		})
	}
}
