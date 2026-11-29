package main

import (
	"errors"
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
