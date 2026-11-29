package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- CONNECT ports ---

func TestParseConnectPortsFlag(t *testing.T) {
	cases := []struct {
		in   string
		want []int
	}{
		{"443", []int{443}},
		{"443,8443", []int{443, 8443}},
		// Spaces around entries are trimmed.
		{" 443 , 8443 ", []int{443, 8443}},
		{"1,65535", []int{1, 65535}},
	}
	for _, c := range cases {
		got, err := parseConnectPortsFlag(c.in)
		if err != nil {
			t.Errorf("parseConnectPortsFlag(%q) error = %v, want none", c.in, err)
			continue
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("parseConnectPortsFlag(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestParseConnectPortsFlagErrors(t *testing.T) {
	cases := []struct {
		in       string
		mentions string // text the error must contain, so the user sees which entry is wrong
	}{
		{"https", "https"},
		{"0", "0"},
		{"65536", "65536"},
		{"-1", "-1"},
		{"44 3", "44 3"},
		// An empty value or entry is an error, not "no ports" or a silent
		// skip: a trailing comma usually means something was left out.
		{"", ""},
		{"443,", ""},
		{"443,,8443", ""},
	}
	for _, c := range cases {
		ports, err := parseConnectPortsFlag(c.in)
		if err == nil {
			t.Errorf("parseConnectPortsFlag(%q) = %v, want an error", c.in, ports)
			continue
		}
		if !strings.Contains(err.Error(), c.mentions) {
			t.Errorf("parseConnectPortsFlag(%q) error = %q, want it to mention %q", c.in, err, c.mentions)
		}
	}
}

func TestConnectPortAllowed(t *testing.T) {
	cases := []struct {
		ports []int
		port  string
		want  bool
	}{
		// An empty list means any port.
		{nil, "25", true},
		{nil, "443", true},
		{[]int{443, 8443}, "443", true},
		{[]int{443, 8443}, "8443", true},
		{[]int{443, 8443}, "25", false},
		{[]int{443, 8443}, "80", false},
		// The dialer reads "0443" as port 443, so the check has to as well.
		{[]int{443}, "0443", true},
		// A service name isn't a number: refused rather than looked up.
		{[]int{443}, "https", false},
		{[]int{443}, "65979", false},
		{[]int{443}, "", false},
	}
	for _, c := range cases {
		p := &Proxy{ConnectPorts: c.ports}
		if got := p.connectPortAllowed(c.port); got != c.want {
			t.Errorf("ConnectPorts %v: connectPortAllowed(%q) = %v, want %v", c.ports, c.port, got, c.want)
		}
	}
}

func TestTunnelPortNotAllowed403(t *testing.T) {
	// If the proxy tried to connect, this Dial would fail and the response
	// would be 502 instead of 403.
	addr, logs := startProxy(t, func(p *Proxy) {
		p.ConnectPorts = []int{443}
		p.Dial = func(string) (net.Conn, error) { return nil, errors.New("should not dial anywhere") }
	})
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "CONNECT mail.example.com:25 HTTP/1.1\r\nHost: mail.example.com:25\r\n\r\n")
	resp := readResponse(t, br, "CONNECT")
	body := readBody(t, resp.Body)
	if resp.StatusCode != 403 {
		t.Errorf("StatusCode = %d, want 403", resp.StatusCode)
	}
	if want := "CONNECT to port 25 not allowed"; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
	expectClosed(t, br)
	waitForLog(t, logs, " 403  ")
}

func TestTunnelPortInListServed(t *testing.T) {
	target := echoServer(t)
	_, portStr, _ := net.SplitHostPort(target)
	port, _ := strconv.Atoi(portStr)
	addr, _ := startProxy(t, func(p *Proxy) { p.ConnectPorts = []int{443, port} })

	conn, br := connect(t, addr, target, "PING")
	defer conn.Close()
	if got := readN(t, br, 4); got != "PING" {
		t.Errorf("echo returned %q, want %q", got, "PING")
	}
}

func TestForwardIgnoresConnectPorts(t *testing.T) {
	// -connect-ports limits CONNECT only: plain HTTP to any port is
	// forwarded as before.
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.ConnectPorts = []int{443} })

	resp, err := proxyClient(t, addr, nil).Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp.Body); resp.StatusCode != 200 || body != "home" {
		t.Errorf("got %d %q, want 200 %q", resp.StatusCode, body, "home")
	}
}

// --- Destination addresses ---

func TestForbiddenIP(t *testing.T) {
	forbidden := []string{
		// Unspecified, and the rest of 0.0.0.0/8 ("this network").
		"0.0.0.0", "0.1.2.3", "::",
		// Loopback.
		"127.0.0.1", "127.255.255.254", "::1",
		// Private: RFC 1918 and IPv6 unique local (fc00::/7). fd00:ec2::254
		// is AWS's IPv6 metadata service.
		"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.40.5",
		"fc00::1", "fd00:ec2::254",
		// Link-local, including the cloud metadata service.
		"169.254.169.254", "169.254.0.1", "fe80::1",
		// Multicast.
		"224.0.0.1", "239.255.255.250", "ff02::1",
		// Carrier-grade NAT (100.64.0.0/10). Alibaba Cloud's metadata
		// service is 100.100.100.200.
		"100.64.0.1", "100.100.100.200", "100.127.255.255",
		// Broadcast.
		"255.255.255.255",
		// IPv4-mapped IPv6 forms count as their IPv4 address: a dual-stack
		// socket connects to them just the same.
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:10.0.0.1",
		"::ffff:100.100.100.200",
	}
	for _, s := range forbidden {
		if !forbiddenIP(net.ParseIP(s)) {
			t.Errorf("forbiddenIP(%s) = false, want true", s)
		}
	}

	public := []string{
		"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "2001:4860:4860::8888",
		"::ffff:8.8.8.8",
		// Just outside 172.16.0.0/12 and 100.64.0.0/10.
		"172.15.255.255", "172.32.0.0", "100.63.255.255", "100.128.0.0",
		// Documentation ranges aren't on the list; the tests use them to
		// stand for public addresses.
		"192.0.2.1", "203.0.113.10", "2001:db8::1",
	}
	for _, s := range public {
		if forbiddenIP(net.ParseIP(s)) {
			t.Errorf("forbiddenIP(%s) = true, want false", s)
		}
	}

	// An address that didn't parse is refused: the check fails closed.
	if !forbiddenIP(nil) {
		t.Errorf("forbiddenIP(nil) = false, want true")
	}
}

func TestIsLocalAddr(t *testing.T) {
	// What net.InterfaceAddrs returns on a server with a public /24 on its
	// interface. IPv4 interface addresses come in the 4-byte form, while
	// net.ParseIP gives the 16-byte form, so the comparison has to treat
	// both as the same address.
	addrs := []net.Addr{
		&net.IPNet{IP: net.ParseIP("127.0.0.1").To4(), Mask: net.CIDRMask(8, 32)},
		&net.IPNet{IP: net.ParseIP("203.0.113.10").To4(), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("2001:db8::10"), Mask: net.CIDRMask(64, 128)},
		&net.IPAddr{IP: net.ParseIP("198.51.100.7")},
	}
	cases := []struct {
		ip   string
		want bool
	}{
		{"203.0.113.10", true},
		{"::ffff:203.0.113.10", true},
		// A neighbor in the same /24 is another machine, not this host.
		{"203.0.113.11", false},
		{"127.0.0.1", true},
		{"127.0.0.2", false},
		{"2001:db8::10", true},
		{"2001:db8::11", false},
		{"198.51.100.7", true},
		{"8.8.8.8", false},
	}
	for _, c := range cases {
		if got := isLocalAddr(net.ParseIP(c.ip), addrs); got != c.want {
			t.Errorf("isLocalAddr(%s) = %v, want %v", c.ip, got, c.want)
		}
	}

	if isLocalAddr(net.ParseIP("127.0.0.1"), nil) {
		t.Errorf("isLocalAddr with no interface addresses = true, want false")
	}
}

func TestCheckDestination(t *testing.T) {
	p := &Proxy{}
	refused := []string{
		"127.0.0.1:80",
		"[::1]:80",
		"10.0.0.1:443",
		"169.254.169.254:80",
		"[::ffff:169.254.169.254]:80",
		// net.ParseIP doesn't take a zone, so a scoped address fails closed.
		"[fe80::1%eth0]:80",
		"not-an-address",
	}
	for _, addr := range refused {
		if err := p.checkDestination(addr); !errors.Is(err, errForbiddenDestination) {
			t.Errorf("checkDestination(%q) = %v, want errForbiddenDestination", addr, err)
		}
	}

	// The error goes to the log, so it says which IP was refused.
	if err := p.checkDestination("10.0.0.1:443"); err == nil || !strings.Contains(err.Error(), "10.0.0.1") {
		t.Errorf("checkDestination error = %v, want it to mention 10.0.0.1", err)
	}

	// Documentation addresses stand for public ones: no interface has them.
	for _, addr := range []string{"192.0.2.1:80", "[2001:db8::1]:443"} {
		if err := p.checkDestination(addr); err != nil {
			t.Errorf("checkDestination(%q) = %v, want nil", addr, err)
		}
	}

	p.AllowPrivate = true
	for _, addr := range append(refused, "192.0.2.1:80") {
		if err := p.checkDestination(addr); err != nil {
			t.Errorf("with AllowPrivate: checkDestination(%q) = %v, want nil", addr, err)
		}
	}
}

// watchAccepts listens on 127.0.0.1 and returns its address and a function
// that reports how many connections others opened to it. The policy has to
// refuse before connect(): a check after the dial would already have
// reached the service. To make the count exact, the function connects once
// more itself and waits for that connection; accepts come in order, so by
// then any earlier connection has been seen.
func watchAccepts(t *testing.T) (addr string, conns func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	from := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			from <- conn.RemoteAddr().String()
			conn.Close()
		}
	}()
	return ln.Addr().String(), func() int {
		t.Helper()
		marker, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer marker.Close()
		n := 0
		timeout := time.After(2 * time.Second)
		for {
			select {
			case f := <-from:
				if f == marker.LocalAddr().String() {
					return n
				}
				n++
			case <-timeout:
				t.Fatal("the marker connection never arrived")
			}
		}
	}
}

func TestDialRefusesPrivate(t *testing.T) {
	target, conns := watchAccepts(t)
	p := NewProxy(NewLogger(io.Discard))

	up, err := p.dial(target)
	if err == nil {
		up.Close()
	}
	if !errors.Is(err, errForbiddenDestination) {
		t.Errorf("dial(%s) error = %v, want errForbiddenDestination", target, err)
	}
	if n := conns(); n != 0 {
		t.Errorf("target saw %d connection(s), want 0", n)
	}
}

// expect403Destination reads the proxy's answer to a request for a refused
// destination: 403 with a fixed body that never says which IP the host
// resolved to, then the connection closed.
func expect403Destination(t *testing.T, br *bufio.Reader, method string) {
	t.Helper()
	resp := readResponse(t, br, method)
	body := readBody(t, resp.Body)
	if resp.StatusCode != 403 {
		t.Errorf("StatusCode = %d, want 403", resp.StatusCode)
	}
	if want := "destination not allowed"; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
	expectClosed(t, br)
}

func TestDestinationForwardLoopback403(t *testing.T) {
	target, conns := watchAccepts(t)
	addr, logs := startProxy(t, func(p *Proxy) { p.AllowPrivate = false })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	expect403Destination(t, br, "GET")
	if n := conns(); n != 0 {
		t.Errorf("target saw %d connection(s), want 0", n)
	}
	// The log keeps the full error, with the IP.
	waitForLog(t, logs, " 403  ")
	waitForLog(t, logs, "127.0.0.1")
}

func TestDestinationHostName403(t *testing.T) {
	// "localhost" is a name, not an IP: only the resolved address shows it's
	// loopback.
	target, conns := watchAccepts(t)
	_, port, _ := net.SplitHostPort(target)
	byName := net.JoinHostPort("localhost", port)
	addr, _ := startProxy(t, func(p *Proxy) { p.AllowPrivate = false })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "GET http://"+byName+"/ HTTP/1.1\r\nHost: "+byName+"\r\n\r\n")
	expect403Destination(t, br, "GET")
	if n := conns(); n != 0 {
		t.Errorf("target saw %d connection(s), want 0", n)
	}
}

func TestDestinationConnectLoopback403(t *testing.T) {
	target, conns := watchAccepts(t)
	addr, logs := startProxy(t, func(p *Proxy) { p.AllowPrivate = false })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	expect403Destination(t, br, "CONNECT")
	if n := conns(); n != 0 {
		t.Errorf("target saw %d connection(s), want 0", n)
	}
	waitForLog(t, logs, " 403  ")
}

func TestAllowPrivateReachesLoopback(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.AllowPrivate = true })

	resp, err := proxyClient(t, addr, nil).Get(o.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if body := readBody(t, resp.Body); resp.StatusCode != 200 || body != "home" {
		t.Errorf("got %d %q, want 200 %q", resp.StatusCode, body, "home")
	}
}
