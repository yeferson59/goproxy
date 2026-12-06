package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// headerBudget is what handleConn allows for one request's line and
// headers with the default MaxHeaderBytes: 64 KB plus the 4096 bytes of
// slack http.Server also adds.
const headerBudget = 64<<10 + 4096

// requestOfSize returns a GET for target in absolute form that is exactly
// size bytes long, padded with one X-Pad header. With complete, the blank
// line that ends the headers is included in size; without it, the headers
// never end, as with a client that keeps sending them.
func requestOfSize(t *testing.T, target string, size int, complete bool) string {
	t.Helper()
	head := "GET " + target + " HTTP/1.1\r\nHost: x\r\n"
	end := ""
	if complete {
		end = "\r\n"
	}
	pad := size - len(head) - len("X-Pad: \r\n") - len(end)
	if pad < 0 {
		t.Fatalf("requestOfSize: %d bytes is too small for a request to %s", size, target)
	}
	return head + "X-Pad: " + strings.Repeat("a", pad) + "\r\n" + end
}

// --- Header cap ---

func TestHeaderLimiter(t *testing.T) {
	l := &headerLimiter{r: strings.NewReader("0123456789")}
	l.setLimit(4)

	buf := make([]byte, 8)
	n, err := l.Read(buf)
	if n != 4 || err != nil || string(buf[:n]) != "0123" {
		t.Fatalf("first Read = %d, %v, %q; want 4, nil, %q (no more than the budget)", n, err, buf[:n], "0123")
	}
	n, err = l.Read(buf)
	if n != 0 || err != io.EOF {
		t.Fatalf("Read with the budget spent = %d, %v; want 0, io.EOF", n, err)
	}
	if !l.spent() {
		t.Errorf("spent() = false after using the whole budget")
	}

	l.setUnlimited()
	rest, err := io.ReadAll(l)
	if err != nil || string(rest) != "456789" {
		t.Fatalf("after setUnlimited, ReadAll = %q, %v; want %q, nil", rest, err, "456789")
	}
	if l.spent() {
		t.Errorf("spent() = true after setUnlimited")
	}
}

func TestHeaderCap431(t *testing.T) {
	o := newOrigin(t)
	addr, logs := startProxy(t, nil)
	conn, br := rawConn(t, addr)

	// Exactly the budget, with headers that never end: the proxy reads every
	// byte before answering, so closing doesn't send a reset that could
	// swallow the 431.
	io.WriteString(conn, requestOfSize(t, o.URL+"/", headerBudget, false))

	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 431 {
		t.Errorf("StatusCode = %d, want 431", resp.StatusCode)
	}
	expectClosed(t, br)
	waitForLog(t, logs, "headers over 65536 bytes")
}

// A request line that never ends makes http.ReadRequest fail with a bare
// io.EOF, the same error as a client that hangs up. Only the limiter can
// tell the two apart.
func TestHeaderCapLongRequestLine431(t *testing.T) {
	addr, _ := startProxy(t, nil)
	conn, br := rawConn(t, addr)

	start := "GET http://x/"
	io.WriteString(conn, start+strings.Repeat("a", headerBudget-len(start)))

	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 431 {
		t.Errorf("StatusCode = %d, want 431", resp.StatusCode)
	}
}

// The budget is MaxHeaderBytes plus 4096: a header block that uses all of
// it still goes through.
func TestHeaderCapExactBudgetForwarded(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, nil)
	conn, br := rawConn(t, addr)

	io.WriteString(conn, requestOfSize(t, o.URL+"/", headerBudget, true))

	resp := readResponse(t, br, "GET")
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "home" {
		t.Errorf("body = %q, want %q", body, "home")
	}
}

// Two requests of 40 KB of headers add up to more than the budget, so the
// second one only passes if the budget starts over for each request.
func TestHeaderCapResetsPerRequest(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, nil)
	conn, br := rawConn(t, addr)

	for i := range 2 {
		io.WriteString(conn, requestOfSize(t, o.URL+"/", 40<<10, true))
		resp := readResponse(t, br, "GET")
		readBody(t, resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: StatusCode = %d, want 200", i+1, resp.StatusCode)
		}
	}
}

// A budget set once per connection would cap only the first request.
func TestHeaderCapAppliesToEveryRequest(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, nil)
	conn, br := rawConn(t, addr)

	io.WriteString(conn, requestOfSize(t, o.URL+"/", 1<<10, true))
	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("first request: StatusCode = %d, want 200", resp.StatusCode)
	}

	io.WriteString(conn, requestOfSize(t, o.URL+"/", headerBudget, false))
	resp = readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 431 {
		t.Errorf("second request: StatusCode = %d, want 431", resp.StatusCode)
	}
}

// After a CONNECT the bytes are the tunnel's, not headers: they go through
// the same bufio.Reader, so the limiter has to be out of the way.
func TestTunnelCarriesMoreThanHeaderCap(t *testing.T) {
	addr, _ := startProxy(t, nil)
	conn, br := connect(t, addr, echoServer(t), "")

	data := strings.Repeat("x", 200<<10)
	go io.WriteString(conn, data)

	if got := readN(t, br, len(data)); got != data {
		t.Errorf("echo returned %d different bytes, want the %d sent", len(got), len(data))
	}
}

// --- Response-header timeout ---

func TestResponseHeaderTimeout504(t *testing.T) {
	target := stallingTarget(t, "")
	addr, logs := startProxy(t, func(p *Proxy) { p.ResponseHeaderTimeout = 200 * time.Millisecond })
	conn, br := rawConn(t, addr)
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	io.WriteString(conn, "GET http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 504 {
		t.Errorf("StatusCode = %d, want 504", resp.StatusCode)
	}
	waitForLog(t, logs, " 504  ")
}

// Interim 1xx responses don't count as the response: a target that sends
// 100 Continue and then nothing is still a target that never answered.
func TestResponseHeaderTimeoutCoversInterim(t *testing.T) {
	target := stallingTarget(t, "HTTP/1.1 100 Continue\r\n\r\n")
	addr, _ := startProxy(t, func(p *Proxy) { p.ResponseHeaderTimeout = 200 * time.Millisecond })
	conn, br := rawConn(t, addr)
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	io.WriteString(conn, "GET http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 504 {
		t.Errorf("StatusCode = %d, want 504", resp.StatusCode)
	}
}

// The timeout ends with the headers: a body that keeps arriving for longer
// than ResponseHeaderTimeout isn't cut.
func TestResponseHeaderTimeoutSparesSlowBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		for range 5 {
			time.Sleep(100 * time.Millisecond)
			io.WriteString(w, "a")
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	addr, _ := startProxy(t, func(p *Proxy) { p.ResponseHeaderTimeout = 200 * time.Millisecond })

	resp, err := proxyClient(t, addr, nil).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "aaaaaa" {
		t.Errorf("body = %q, want %q", body, "aaaaaa")
	}
}

// --- Stall timeout ---

// tcpPair returns both ends of a real TCP connection on 127.0.0.1.
func tcpPair(t *testing.T) (a, b net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()
	a, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b = <-accepted
	if b == nil {
		t.Fatal("accepting the other end failed")
	}
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})
	return a, b
}

// expectReadTimeout requires a Read on c to fail with a timeout within a
// second. The Read runs in a goroutine so a missing deadline fails the
// test instead of hanging it; closing c at cleanup releases it.
func expectReadTimeout(t *testing.T, c net.Conn, why string) {
	t.Helper()
	errc := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 1))
		errc <- err
	}()
	select {
	case err := <-errc:
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("Read = %v, want a timeout (%s)", err, why)
		}
	case <-time.After(time.Second):
		t.Fatalf("Read still blocked after 1s (%s)", why)
	}
}

// floodingTarget is a target that writes 32 KB chunks as fast as it can
// until a write fails, then closes stopped. With httpReply it first reads
// the request's headers and answers with an endless chunked body; without
// it, it floods raw bytes right after accepting, as the far end of a
// tunnel. The body has no end on purpose: a proxy that read it to the end
// before giving up, as net/http's body.Close does, would never stop.
func floodingTarget(t *testing.T, httpReply bool) (addr string, stopped <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	done := make(chan struct{})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		defer close(done)
		if httpReply {
			br := bufio.NewReader(conn)
			for {
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if line == "\r\n" {
					break
				}
			}
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n")
		}
		chunk := make([]byte, 32<<10)
		if httpReply {
			// One chunk of 0x8000 bytes, framed, repeated forever.
			chunk = append([]byte("8000\r\n"), append(chunk, "\r\n"...)...)
		}
		for {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}()
	return ln.Addr().String(), done
}

func TestDeadlineConnCloseWrite(t *testing.T) {
	a, b := tcpPair(t)

	closeWrite(&deadlineConn{Conn: a})

	b.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := b.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("peer Read = %d, %v; want 0, io.EOF (the wrapper has to pass CloseWrite on)", n, err)
	}
}

// Six bytes 50 ms apart take 300 ms in all, longer than the 200 ms
// timeout: they only all arrive if each Read renews the deadline. Then the
// peer goes quiet and the next Read has to time out.
func TestDeadlineConnRenewsReads(t *testing.T) {
	a, b := tcpPair(t)
	dc := &deadlineConn{Conn: a, readTimeout: 200 * time.Millisecond}
	go func() {
		for range 6 {
			time.Sleep(50 * time.Millisecond)
			b.Write([]byte("x"))
		}
	}()

	buf := make([]byte, 1)
	for i := range 6 {
		if _, err := dc.Read(buf); err != nil {
			t.Fatalf("read %d: %v (the deadline has to renew while bytes keep coming)", i+1, err)
		}
	}
	expectReadTimeout(t, dc, "the peer went quiet longer than readTimeout")
}

// With readTimeout at zero, a deadline set by whoever owns the connection
// has to stay in force: Read mustn't clear or replace it.
func TestDeadlineConnZeroLeavesDeadline(t *testing.T) {
	a, _ := tcpPair(t)
	dc := &deadlineConn{Conn: a}

	dc.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	expectReadTimeout(t, dc, "the absolute deadline set before Read")
}

// A target that sends the headers and part of the body, then goes quiet.
// The headers are out, so the proxy can only cut the connection; the
// client sees a body shorter than its Content-Length.
func TestForwardTargetStallsBody(t *testing.T) {
	target := stallingTarget(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n0123456789")
	addr, logs := startProxy(t, func(p *Proxy) { p.StallTimeout = 200 * time.Millisecond })
	conn, br := rawConn(t, addr)
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	io.WriteString(conn, "GET http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

	resp := readResponse(t, br, "GET")
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if _, err := io.ReadAll(resp.Body); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("reading the body: %v; want io.ErrUnexpectedEOF (the proxy closing after the stall), not our own deadline", err)
	}
	waitForLog(t, logs, "i/o timeout")
}

// A client that asks for a big response and stops reading it. Once the
// socket buffers fill, the proxy's writes block; after StallTimeout it
// gives up and closes the target too, which ends the target's writes.
func TestForwardClientStopsReading(t *testing.T) {
	target, stopped := floodingTarget(t, true)
	addr, logs := startProxy(t, func(p *Proxy) { p.StallTimeout = 300 * time.Millisecond })
	conn, _ := rawConn(t, addr)
	// A small receive buffer fills sooner.
	conn.(*net.TCPConn).SetReadBuffer(4096)

	io.WriteString(conn, "GET http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("the target was still writing after 3s: the proxy never gave up on a client that stopped reading")
	}
	waitForLog(t, logs, "i/o timeout")
}

// net/http hides the timeout from reading the client's body (see forward),
// so a stalled upload ends in 502; the log still says what happened.
func TestForwardClientStallsBody502(t *testing.T) {
	o := newOrigin(t)
	addr, logs := startProxy(t, func(p *Proxy) { p.StallTimeout = 200 * time.Millisecond })
	conn, br := rawConn(t, addr)
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	// Content-Length promises 10 bytes and only 5 come.
	io.WriteString(conn, "POST "+o.URL+"/echo HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nhello")

	resp := readResponse(t, br, "POST")
	readBody(t, resp.Body)
	if resp.StatusCode != 502 {
		t.Errorf("StatusCode = %d, want 502", resp.StatusCode)
	}
	waitForLog(t, logs, "read tcp")
	if !strings.Contains(logs.String(), "i/o timeout") {
		t.Errorf("log doesn't show the timeout:\n%s", logs.String())
	}
}

// A target that never reads the upload. The client keeps writing, so the
// proxy's writes to the target are what stall. The proxy answers while the
// client is still sending, which can turn the response into a reset, so
// the test reads the log instead. Once the write stalls, the proxy must
// stop reading the upload too: socket buffers hold a few MB, so a client
// that got the whole 64 MB body out was read into nothing (net/http's
// body.Close drains what's left) instead of being cut off.
func TestForwardTargetStopsReadingUpload(t *testing.T) {
	const size = 64 << 20
	target := stallingTarget(t, "")
	addr, logs := startProxy(t, func(p *Proxy) { p.StallTimeout = 300 * time.Millisecond })
	conn, _ := rawConn(t, addr)

	io.WriteString(conn, "POST http://"+target+"/ HTTP/1.1\r\nHost: "+target+"\r\nContent-Length: 67108864\r\n\r\n")
	written := make(chan int, 1)
	go func() {
		n := 0
		chunk := make([]byte, 64<<10)
		for {
			m, err := conn.Write(chunk)
			n += m
			if err != nil {
				written <- n
				return
			}
		}
	}()

	waitForLog(t, logs, " 502  ")
	if !strings.Contains(logs.String(), "write tcp") {
		t.Errorf("log doesn't show the stalled write to the target:\n%s", logs.String())
	}
	if n := <-written; n >= size {
		t.Errorf("client got %d bytes out, the whole %d-byte body: the proxy kept reading the upload after the target stalled", n, size)
	}
}

// An upload that keeps moving, one byte every 100 ms, takes 600 ms in all:
// three times StallTimeout, and it still has to go through.
func TestForwardSlowUploadKeepsMoving(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) { p.StallTimeout = 200 * time.Millisecond })
	conn, br := rawConn(t, addr)

	io.WriteString(conn, "POST "+o.URL+"/echo HTTP/1.1\r\nHost: x\r\nContent-Length: 6\r\n\r\n")
	for range 6 {
		time.Sleep(100 * time.Millisecond)
		io.WriteString(conn, "a")
	}

	resp := readResponse(t, br, "POST")
	if resp.StatusCode != 200 {
		t.Errorf("StatusCode = %d, want 200", resp.StatusCode)
	}
	if body := readBody(t, resp.Body); body != "aaaaaa" {
		t.Errorf("body = %q, want %q", body, "aaaaaa")
	}
}

// In a tunnel, a client that stops reading stalls the copy toward it. The
// other copy is waiting on the client, which sends nothing, so it only
// ends if the tunnel tears both down when one fails.
func TestTunnelClientStopsReading(t *testing.T) {
	target, _ := floodingTarget(t, false)
	addr, logs := startProxy(t, func(p *Proxy) { p.StallTimeout = 300 * time.Millisecond })
	conn, _ := connect(t, addr, target, "")
	conn.(*net.TCPConn).SetReadBuffer(4096)

	waitForLog(t, logs, "closed  0B↑")
}

// Between requests the client gets IdleTimeout, not StallTimeout: the read
// renewal used while forwarding has to be off again once the request is
// done.
func TestKeepAliveIdleNotCutByStallTimeout(t *testing.T) {
	o := newOrigin(t)
	addr, _ := startProxy(t, func(p *Proxy) {
		p.StallTimeout = 200 * time.Millisecond
		p.IdleTimeout = 2 * time.Second
	})
	conn, br := rawConn(t, addr)

	for i := range 2 {
		if i == 1 {
			time.Sleep(500 * time.Millisecond)
		}
		io.WriteString(conn, "GET "+o.URL+"/ HTTP/1.1\r\nHost: x\r\n\r\n")
		resp := readResponse(t, br, "GET")
		readBody(t, resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("request %d: StatusCode = %d, want 200", i+1, resp.StatusCode)
		}
	}
}

// A quiet tunnel isn't a stall: tunnel reads don't get StallTimeout.
func TestTunnelReadsHaveNoStallTimeout(t *testing.T) {
	addr, _ := startProxy(t, func(p *Proxy) { p.StallTimeout = 200 * time.Millisecond })
	conn, br := connect(t, addr, echoServer(t), "")

	time.Sleep(500 * time.Millisecond)
	io.WriteString(conn, "still here")
	if got := readN(t, br, len("still here")); got != "still here" {
		t.Errorf("echo returned %q, want %q", got, "still here")
	}
}

// --- -max-conns ---

func TestMaxConns503(t *testing.T) {
	addr, logs := startProxy(t, func(p *Proxy) { p.MaxConns = 1 })
	// The first client connects and sends nothing: it holds the only slot.
	rawConn(t, addr)

	conn, br := rawConn(t, addr)
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	resp := readResponse(t, br, "GET")
	readBody(t, resp.Body)
	if resp.StatusCode != 503 {
		t.Errorf("StatusCode = %d, want 503", resp.StatusCode)
	}
	expectClosed(t, br)
	waitForLog(t, logs, "-max-conns 1 reached")
}

// probe connects, sends nothing and reads until the proxy closes. A
// refused client gets a 503 first; a served one is closed after
// IdleTimeout without a byte. Sending nothing matters: a refused client
// that had sent a request could see a reset instead of the 503.
func probe(t *testing.T, addr string) string {
	t.Helper()
	conn, _ := rawConn(t, addr)
	defer conn.Close()
	b, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	return string(b)
}

// The slot has to come back when a connection ends, or the proxy would
// refuse everyone after MaxConns clients had come and gone.
func TestMaxConnsFreesSlot(t *testing.T) {
	addr, _ := startProxy(t, func(p *Proxy) {
		p.MaxConns = 1
		p.IdleTimeout = 200 * time.Millisecond
	})
	first, _ := rawConn(t, addr)
	if got := probe(t, addr); !strings.HasPrefix(got, "HTTP/1.1 503") {
		t.Fatalf("second client got %q, want a 503 while the first holds the only slot", got)
	}

	first.Close()

	// The slot is freed in the proxy's goroutine once it sees the close,
	// so a client right after may still be refused for a moment.
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := probe(t, addr)
		if got == "" {
			return
		}
		if !strings.HasPrefix(got, "HTTP/1.1 503") {
			t.Fatalf("got %q, want a 503 or a silent close after IdleTimeout", got)
		}
		if time.Now().After(deadline) {
			t.Fatal("still refused 2s after the only client left: the slot was never freed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// MaxConns = 0 means no limit, not no connections. A nil semaphore
// channel in a select with a default case would refuse every client.
func TestMaxConnsZeroMeansNoLimit(t *testing.T) {
	addr, _ := startProxy(t, func(p *Proxy) {
		p.MaxConns = 0
		p.IdleTimeout = 200 * time.Millisecond
	})
	rawConn(t, addr)
	rawConn(t, addr)

	if got := probe(t, addr); got != "" {
		t.Fatalf("third client got %q, want to be served (closed silently after IdleTimeout)", got)
	}
}

// --- -tunnel-idle ---

func TestTunnelIdleCloses(t *testing.T) {
	addr, logs := startProxy(t, func(p *Proxy) { p.TunnelIdle = 200 * time.Millisecond })
	conn, br := connect(t, addr, echoServer(t), "")
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	expectClosed(t, br)
	waitForLog(t, logs, "idle 200ms, closing")
}

// A byte every 100 ms, for 900 ms in all, keeps a tunnel with a 300 ms
// idle timeout open.
func TestTunnelIdleKeptOpenByTraffic(t *testing.T) {
	addr, _ := startProxy(t, func(p *Proxy) { p.TunnelIdle = 300 * time.Millisecond })
	conn, br := connect(t, addr, echoServer(t), "")

	for i := range 9 {
		time.Sleep(100 * time.Millisecond)
		io.WriteString(conn, "x")
		if got := readN(t, br, 1); got != "x" {
			t.Fatalf("echo %d returned %q, want %q", i+1, got, "x")
		}
	}
}

// Only the target sends, as in a long download. The client side is quiet
// the whole time, so the idle deadline has to be shared: data going down
// must keep the upstream read from timing out too.
func TestTunnelIdleOneWayTraffic(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		ln.Close()
	})
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		for range 9 {
			time.Sleep(100 * time.Millisecond)
			if _, err := conn.Write([]byte("x")); err != nil {
				return
			}
		}
		<-done
	}()
	addr, _ := startProxy(t, func(p *Proxy) { p.TunnelIdle = 300 * time.Millisecond })
	conn, br := connect(t, addr, ln.Addr().String(), "")
	conn.SetDeadline(time.Now().Add(3 * time.Second))

	if got := readN(t, br, 9); got != "xxxxxxxxx" {
		t.Errorf("got %q, want 9 x's", got)
	}
	// Once the target stops sending, the tunnel is idle and has to close.
	expectClosed(t, br)
}

// Both copies time out at the same moment; the idle line must still be
// logged once per tunnel, not once per copy.
func TestTunnelIdleLoggedOnce(t *testing.T) {
	addr, logs := startProxy(t, func(p *Proxy) { p.TunnelIdle = 200 * time.Millisecond })
	conn, br := connect(t, addr, echoServer(t), "")
	conn.SetDeadline(time.Now().Add(2 * time.Second))

	expectClosed(t, br)
	waitForLog(t, logs, "closed  ")
	if n := strings.Count(logs.String(), "idle 200ms, closing"); n != 1 {
		t.Errorf("idle line logged %d times, want 1; log:\n%s", n, logs.String())
	}
}
