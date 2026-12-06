package main

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
)

// parseConnectPortsFlag turns the value of -connect-ports, a comma-separated
// list of port numbers, into the list Proxy.ConnectPorts expects.
//
// Any entry that isn't a port from 1 to 65535, including an empty one left
// by a stray comma, is an error that names it, so a typo stops the proxy at
// startup instead of opening the tunnel to the wrong ports or none.
func parseConnectPortsFlag(s string) ([]int, error) {
	var ports []int

	for entry := range strings.SplitSeq(s, ",") {
		entry = strings.TrimSpace(entry)

		if entry == "" {
			return nil, errors.New("empty port in connect ports")
		}

		port, err := strconv.Atoi(entry)
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid port in connect ports: " + entry)
		}

		ports = append(ports, port)
	}

	return ports, nil
}

// connectPortAllowed reports whether a CONNECT may reach port, the text after
// the colon in "host:port". With ConnectPorts empty, every port may.
// Otherwise port must be a number in the list; anything else, such as a
// service name like "https", is refused rather than looked up.
func (p *Proxy) connectPortAllowed(port string) bool {
	if len(p.ConnectPorts) == 0 {
		return true
	}

	portNum, err := strconv.Atoi(port)
	if err != nil {
		return false
	}

	if !slices.Contains(p.ConnectPorts, portNum) {
		return false
	}

	return true
}

// forbiddenIP reports whether ip is an address the proxy must not connect
// to unless -allow-private is given: anything that isn't the public
// internet. That covers unspecified and the rest of 0.0.0.0/8, loopback,
// private (RFC 1918 and fc00::/7), link-local unicast (169.254.0.0/16, home
// of the cloud metadata service, and fe80::/10), multicast, carrier-grade
// NAT (100.64.0.0/10, where Alibaba Cloud keeps its metadata service) and
// the IPv4 broadcast address.
//
// IPv4-mapped IPv6 forms (::ffff:a.b.c.d) count as their IPv4 address,
// because a dual-stack socket connects to them just the same. A nil ip, an
// address that didn't parse, is forbidden, so the check fails closed.
func forbiddenIP(ip net.IP) bool {
	if ip == nil {
		return true
	}

	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return true
	}

	_, ipNet, _ := net.ParseCIDR("0.0.0.0/8")
	if ipNet.Contains(ip) {
		return true
	}

	_, ipNet, _ = net.ParseCIDR("100.64.0.0/10")
	if ipNet.Contains(ip) {
		return true
	}

	_, ipNet, _ = net.ParseCIDR("255.255.255.255/32")
	if ipNet.Contains(ip) {
		return true
	}

	return false
}

// isLocalAddr reports whether ip is one of this host's own addresses, as
// listed in addrs (what net.InterfaceAddrs returns). A connection to one of
// them never leaves the host, so the provider's firewall doesn't apply and
// services closed to the outside answer; that holds even for a public IP
// on the interface, which forbiddenIP lets through.
//
// The match is exact, not by network: a public /24 on the interface holds
// other machines too, and those stay reachable.
func isLocalAddr(ip net.IP, addrs []net.Addr) bool {
	for _, addr := range addrs {
		switch v := addr.(type) {
		case *net.IPNet:
			if v.IP.Equal(ip) {
				return true
			}
		case *net.IPAddr:
			if v.IP.Equal(ip) {
				return true
			}
		}
	}

	return false
}

// errForbiddenDestination marks a dial refused by the destination policy.
// statusForUpstreamError turns it into 403, and the client gets a fixed body,
// so it never learns which IP a host name resolved to.
var errForbiddenDestination = errors.New("destination not allowed")

// checkDestination decides whether the proxy may connect to address, the
// "ip:port" the dialer is about to connect a socket to. It runs as the
// dialer's Control hook, after DNS and right before connect(), so the IP it
// checks is the one the connection goes to: a host name that resolves to a
// private address, or a DNS answer that changes between a check and the
// dial, can't get past it.
//
// With AllowPrivate set, every address passes. Otherwise the address is
// refused when its IP doesn't parse, is forbiddenIP, or is one of this
// host's own interface addresses, read on every call so a changed IP is
// seen; failing to read them refuses too. The error wraps
// errForbiddenDestination and says which IP and why, for the log.
func (p *Proxy) checkDestination(address string) error {
	if p.AllowPrivate {
		return nil
	}

	address = strings.TrimSpace(address)

	if address == "" {
		return fmt.Errorf("%w: empty address", errForbiddenDestination)
	}

	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %v", errForbiddenDestination, err)
	}

	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("%w: %s is not an IP address", errForbiddenDestination, host)
	}

	if forbiddenIP(ip) {
		return fmt.Errorf("%w: %s is forbidden", errForbiddenDestination, ip)
	}

	netAddrs, err := net.InterfaceAddrs()
	if err != nil {
		return fmt.Errorf("%w: reading local addresses: %v", errForbiddenDestination, err)
	}

	if isLocalAddr(ip, netAddrs) {
		return fmt.Errorf("%w: %s is a local address", errForbiddenDestination, ip)
	}

	return nil
}
