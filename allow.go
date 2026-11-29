package main

import (
	"errors"
	"net"
	"strings"
)

// parseAllowFlag turns the value of -allow, a comma-separated list of CIDRs
// or bare IPs, into the networks Proxy.Allow expects. A bare IP is a network
// of one address (/32 for IPv4, /128 for IPv6).
//
// Any entry that isn't a valid CIDR or IP, including an empty one left by a
// stray comma, is an error that names it, so a typo stops the proxy at
// startup instead of letting in the wrong clients or locking out the right
// ones.
func parseAllowFlag(s string) ([]*net.IPNet, error) {
	var allowList []*net.IPNet
	entries := strings.SplitSeq(strings.TrimSpace(s), ",")

	for entry := range entries {
		entry = strings.TrimSpace(entry)

		if entry == "" {
			return nil, errors.New("empty IP address in allow list")
		}

		var ipnet *net.IPNet

		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)

			if ip == nil {
				return nil, errors.New("invalid IP address in allow list: " + entry)
			}

			if ip.To4() != nil {
				ipnet = new(net.IPNet{
					IP:   ip.To4(),
					Mask: net.CIDRMask(32, 32),
				})
			} else {
				ipnet = new(net.IPNet{
					IP:   ip,
					Mask: net.CIDRMask(128, 128),
				})
			}
		} else {
			var err error

			_, ipnet, err = net.ParseCIDR(entry)
			if err != nil {
				return nil, errors.New("invalid CIDR in allow list: " + entry)
			}
		}

		allowList = append(allowList, ipnet)
	}

	return allowList, nil
}
