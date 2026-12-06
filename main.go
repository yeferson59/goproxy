// goproxy is a forward HTTP proxy written to learn how a proxy works on the
// inside: it accepts TCP connections, forwards plain HTTP requests and opens
// CONNECT tunnels for HTTPS.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "address the proxy listens on")
	verbose := flag.Bool("v", false, "print the headers of every request and response")
	open := flag.Bool("open", false, "run without -auth or -allow on a non-loopback address (an open proxy)")
	authFlag := flag.String("auth", "", "require clients to authenticate as user:password (Basic)")
	allowFlag := flag.String("allow", "", "only accept clients from these comma-separated CIDRs or IPs")
	connectPortsFlag := flag.String("connect-ports", "443", "ports CONNECT may reach, comma-separated")
	allowPrivate := flag.Bool("allow-private", false, "allow destinations on loopback, private, link-local and this host's own addresses")
	maxConns := flag.Int("max-conns", 512, "maximum concurrent client connections (0 for no limit)")
	tunnelIdle := flag.Duration("tunnel-idle", 0, "close a CONNECT tunnel after this long with no data either way (0 for never)")
	flag.Parse()

	// Checked before listening, so a bad value never leaves the port open
	// for even a moment.
	var auth string
	if *authFlag != "" {
		var err error
		auth, err = parseAuthFlag(*authFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "invalid -auth:", err)

			os.Exit(1)
		}
	}

	var allow []*net.IPNet
	if *allowFlag != "" {
		var err error
		allow, err = parseAllowFlag(*allowFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "invalid -allow:", err)

			os.Exit(1)
		}
	}

	connectPorts, err := parseConnectPortsFlag(*connectPortsFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid -connect-ports:", err)

		os.Exit(1)
	}

	if *maxConns < 0 {
		fmt.Fprintln(os.Stderr, "invalid -max-conns: must be 0 or more")

		os.Exit(1)
	}

	if *tunnelIdle < 0 {
		fmt.Fprintln(os.Stderr, "invalid -tunnel-idle: must be 0 or more")

		os.Exit(1)
	}

	// -addr is resolved once, and both the open-proxy check and the listener
	// use that address, so what gets checked is what gets bound. The check
	// runs before listening, so a refusal never opens the port. With -open
	// the proxy still starts open, but says so on every start.
	tcpAddr, err := net.ResolveTCPAddr("tcp", *addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid -addr:", err)

		os.Exit(1)
	}

	if runsOpen(tcpAddr, auth, allow) {
		if !*open {
			fmt.Fprintf(os.Stderr, "refusing to run an open proxy on %s: add -auth or -allow, or pass -open\n", tcpAddr)

			os.Exit(1)
		}

		fmt.Fprintf(os.Stderr, "warning: open proxy on %s: anyone who can reach it can use it\n", tcpAddr)
	}

	ln, err := net.ListenTCP("tcp", tcpAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot listen:", err)

		os.Exit(1)
	}

	p := NewProxy(NewLogger(os.Stdout))
	p.Verbose = *verbose
	p.Auth = auth
	p.Allow = allow
	p.ConnectPorts = connectPorts
	p.AllowPrivate = *allowPrivate
	p.MaxConns = *maxConns
	p.TunnelIdle = *tunnelIdle

	// Closing the listener makes Accept fail with net.ErrClosed, which Serve
	// treats as a normal shutdown. Connections that are still open aren't
	// waited for: the process exits and the OS closes them.
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		ln.Close()
	}()

	fmt.Println("goproxy listening on", ln.Addr())
	if err := p.Serve(ln); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)

		os.Exit(1)
	}
}

// runsOpen reports whether listening on addr with these -auth and -allow
// values would accept clients from other machines with nothing to stop
// them. A missing or unspecified IP (":8080", "0.0.0.0") means every
// interface, so it counts as exposed; only loopback keeps other machines
// out on its own.
func runsOpen(addr *net.TCPAddr, auth string, allow []*net.IPNet) bool {
	if auth != "" || len(allow) > 0 || addr.IP.IsLoopback() {
		return false
	}

	return true
}
