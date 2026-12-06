package main

import (
	"io"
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
