# goproxy

[![CI](https://github.com/yeferson59/goproxy/actions/workflows/ci.yml/badge.svg)](https://github.com/yeferson59/goproxy/actions/workflows/ci.yml)

A forward HTTP proxy written from scratch in Go using only the standard
library. It forwards plain HTTP requests, tunnels HTTPS through `CONNECT`, and
logs each request and tunnel to the terminal while you browse.

It was built to learn how a proxy works on the inside, not to be a production
tool. The proxy works directly on TCP sockets from `net`. It uses `net/http`
only to parse and write HTTP messages, and never `http.Server`,
`http.Transport`, `http.Client` or `httputil`. Accepting connections,
rewriting requests, removing hop-by-hop headers, keep-alive and the
bidirectional tunnel are all written by hand.

## Quick start

You need Go 1.27.4 or newer. There are no external dependencies.

```sh
git clone https://github.com/yeferson59/goproxy.git
cd goproxy
go run .
```

```
goproxy listening on 127.0.0.1:8080
```

In a second terminal, send traffic through it:

```sh
curl -x http://127.0.0.1:8080 http://example.com/    # plain HTTP, forwarded
curl -x http://127.0.0.1:8080 https://example.com/   # HTTPS, tunneled
```

Press `Ctrl+C` to stop the proxy.

## Usage

```sh
go run . [-addr host:port] [-v] [-auth user:password] [-allow list] [-open]
         [-connect-ports list] [-allow-private] [-max-conns n] [-tunnel-idle d]
# or build a binary (it is git-ignored)
go build -o goproxy . && ./goproxy -v
```

| Flag             | Default          | Description                                                                                                                  |
| ---------------- | ---------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| `-addr`          | `127.0.0.1:8080` | Address the proxy listens on.                                                                                                |
| `-v`             | off              | Print the full headers of every HTTP request and response, before and after hop-by-hop headers are removed.                  |
| `-auth`          | off              | Require every client to send `user:password` with Basic authentication. See [Authentication](#authentication).               |
| `-allow`         | off              | Only accept clients from these comma-separated CIDRs or IPs. See [Client allowlist](#client-allowlist).                      |
| `-open`          | off              | Start without `-auth` or `-allow` on a non-loopback address. See [Running open](#running-open).                              |
| `-connect-ports` | `443`            | Ports a `CONNECT` tunnel may reach, comma-separated. See [Destination policy](#destination-policy).                          |
| `-allow-private` | off              | Let the proxy connect to loopback, private, link-local and its own addresses. See [Destination policy](#destination-policy). |
| `-max-conns`     | `512`            | Maximum client connections served at once; `0` for no limit. See [Limits](#limits).                                          |
| `-tunnel-idle`   | off              | Close a `CONNECT` tunnel after this long with no data either way, such as `10m`. See [Limits](#limits).                      |

> [!WARNING]
> The proxy listens on `127.0.0.1` by default, so nobody else on your
> network can use it. On any other address it refuses to start unless
> `-auth` or `-allow` is set (see [Running open](#running-open)). A client
> that gets in can reach only public addresses, and through `CONNECT` only
> port 443 (see [Destination policy](#destination-policy)).

**Using it from a browser:** set the HTTP and HTTPS proxy to
`127.0.0.1:8080`. On Windows that's _Settings → Network & internet → Proxy →
Manual proxy setup_ (see the [screenshot](evidences/proxy_config_windows.png));
Firefox has its own network settings. When running under WSL2, a Windows
browser can usually reach WSL's `localhost`. Remove the proxy setting when
you're done.

## Authentication

With `-auth user:password`, every request and every `CONNECT` must carry
those credentials in a `Proxy-Authorization: Basic …` header. Anything else
gets `407 Proxy Authentication Required` with
`Proxy-Authenticate: Basic realm="goproxy"`, and the connection is closed.
The check runs on each request, so credentials sent once don't cover the
next request on the same connection.

```sh
go run . -auth user:pass
```

```sh
curl -I -x http://127.0.0.1:8080 http://example.com/            # 407
curl -I -x http://user:pass@127.0.0.1:8080 http://example.com/  # 200
```

The password may contain `:`, since everything after the first `:` belongs
to it. goproxy refuses to start when the value has no `:`, or when the user
or the password is empty, so `-auth "admin:$PASS"` with `PASS` unset stops
the proxy instead of leaving it protected by an empty password. With `-v`,
the header dump shows `Proxy-Authorization: Basic [redacted]`, and the
credentials are never written to the log.

> [!WARNING]
> Basic authentication isn't encryption. The user and password travel in
> base64, readable by anyone who can see the traffic between the client and
> the proxy, so use it on a network you trust. A password given on the
> command line is also visible to other users in `ps`, and it's stored in the
> systemd unit when goproxy runs as a service. A users file, planned for
> later, will fix that.

## Client allowlist

With `-allow`, only clients connecting from the listed networks can use the
proxy. The value is a comma-separated list of CIDRs or bare IPs, and a bare
IP counts as a single address (`/32` for IPv4, `/128` for IPv6).

```sh
go run . -addr 0.0.0.0:8080 -allow 192.168.40.0/24,127.0.0.1
```

A connection from any other address is closed as soon as it's accepted,
before anything is read and without a response, so the port doesn't reveal
that there's a proxy on it. curl reports an error such as
`Connection reset by peer`, and the log shows a `refused: not in -allow`
line with the client's address.

`-allow` and `-auth` combine: a client must connect from a listed network
and then send valid credentials on every request.

Loopback isn't implied. A client that reaches the proxy as `localhost` may
connect over IPv6 from `::1`, which `127.0.0.1` doesn't cover, so list both
(`-allow 127.0.0.1,::1`) if your clients use `localhost`. On `0.0.0.0`, IPv4
clients still match IPv4 networks.

An entry that isn't a valid CIDR or IP, or an empty one left by a stray
comma, stops the proxy at startup with `invalid -allow: …`.

> [!NOTE]
> `-allow` checks the address the TCP connection comes from, so anything in
> between that opens its own connection to goproxy hides the real client.
> In the WSL2 setup from the [iPhone run](#manual-testing), the
> `netsh interface portproxy` rule does that: the connection reaches WSL
> from Windows, not from the phone, so `-allow 192.168.40.0/24` doesn't
> match it. The `refused` line in the log shows the address goproxy sees.
> Allowing that address lets in every client Windows relays, so in that
> setup the scope of the Windows Firewall rule is what limits who gets in.
> Use `-auth` as well.

## Running open

On an address other than loopback, goproxy refuses to start unless `-auth`
or `-allow` is set:

```sh
go run . -addr 0.0.0.0:8080
```

```
refusing to run an open proxy on 0.0.0.0:8080: add -auth or -allow, or pass -open
```

Loopback means `127.0.0.0/8` and `::1`, or a host name that resolves to one
of them: `localhost`, or the machine's own name, which `/etc/hosts` often
maps to `127.0.1.1`. `0.0.0.0`, `::` and an empty host (`-addr :8080`) mean
every interface, so they count as exposed, and so does any LAN or public
address. goproxy resolves `-addr` once, checks that address and listens on
it, so a refusal never opens the port.

`-open` lets goproxy start anyway, with a warning on every start:

```
warning: open proxy on 0.0.0.0:8080: anyone who can reach it can use it
```

It's a deliberate escape hatch for a network you fully control, not a
supported mode: anyone who can reach the port can use the proxy, and
through it reach any public address from the host's IP (and everything
else too with `-allow-private`). With `-auth` or `-allow`, or on loopback,
`-open` changes nothing.

If goproxy runs as a service on another address, as on the server below, its
command line needs `-auth` or `-allow` (or `-open`) from this version on, or
the service won't start. An `-addr` that doesn't resolve stops goproxy with
`invalid -addr: …`.

## Destination policy

goproxy connects only to public addresses, and a `CONNECT` tunnel reaches
only port 443. That keeps a client that gets past `-auth` or `-allow` from
using the proxy to reach the network it runs on: services on loopback or
the LAN, or a cloud server's metadata service at `169.254.169.254`, which
can hand out the server's credentials.

```sh
curl -x http://127.0.0.1:8080 http://127.0.0.1:3000/     # 403 destination not allowed
curl -x http://127.0.0.1:8080 http://169.254.169.254/    # 403 destination not allowed
curl -x http://127.0.0.1:8080 -p http://example.com:25/  # CONNECT gets 403
```

**Ports.** `-connect-ports 443,8443` sets the ports a `CONNECT` may reach.
Any other port gets `403 CONNECT to port 25 not allowed` before anything is
dialed, so the tunnel can't carry spam to a mail server or reach other
non-HTTPS services. A port given as a name (`host:https`) is refused rather
than looked up. Plain HTTP forwarding isn't limited by port. An invalid or
empty entry stops the proxy at startup with `invalid -connect-ports: …`.

**Addresses.** Unless `-allow-private` is given, forwarding and `CONNECT`
refuse these destinations, including their IPv4-mapped IPv6 forms
(`::ffff:a.b.c.d`):

| Addresses                                                   | What they are                                                            |
| ----------------------------------------------------------- | ------------------------------------------------------------------------ |
| `127.0.0.0/8`, `::1`                                        | Loopback                                                                 |
| `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7` | Private networks                                                         |
| `169.254.0.0/16`, `fe80::/10`                               | Link-local, home of the cloud metadata service                           |
| `100.64.0.0/10`                                             | Carrier-grade NAT; Alibaba Cloud's metadata service is `100.100.100.200` |
| `0.0.0.0/8`, `::`                                           | Unspecified                                                              |
| `224.0.0.0/4`, `ff00::/8`, `255.255.255.255`                | Multicast and broadcast                                                  |
| The host's own interface addresses                          | Even public ones (see below)                                             |

The last row matters on a server whose public IP is on its network
interface. A connection from the host to its own public IP never leaves the
machine, so the provider's firewall doesn't apply, and services closed to
the outside (a database, an admin panel) would answer. It also stops the
proxy from connecting to itself.

The check looks at the resolved IP, not the host name, and it runs on the
dialer's `Control` hook, right before the socket connects. A name that
resolves to a private address (`localhost`, or a public DNS name that
points at `127.0.0.1`) gets `403` too, a DNS answer that changes between a
check and the dial (DNS rebinding) can't slip through, and a refused
address never sees a connection. The client gets the fixed body
`destination not allowed`, so it can't learn which IP a name resolved to.
The log line keeps the full reason.

`-allow-private` turns the address check off, for example to reach a router
or a local development server through the proxy. The port check still
applies.

> [!NOTE]
> The policy is on by default, on every listen address. A browser that
> sends everything through goproxy can't reach `localhost` or LAN devices
> through it without `-allow-private`, although browsers usually skip the
> proxy for `localhost` anyway. If goproxy runs as a service whose clients
> need private addresses, add `-allow-private` to its command line.

## Limits

These limits keep one client, or one slow target, from holding the proxy's
goroutines and sockets forever, and keep a flood of connections from using
up the host.

| Limit                                             | Default | When it's hit                                                     |
| ------------------------------------------------- | ------- | ----------------------------------------------------------------- |
| Request line plus headers                         | 64 KB   | `431 Request Header Fields Too Large`, then the connection closes |
| Waiting for the target's response headers         | 30 s    | `504 Gateway Timeout`                                             |
| A single read or write that moves no data         | 30 s    | The request ends (see *Stalls* below)                             |
| Client connections at once (`-max-conns`)         | 512     | A new client gets `503 Service Unavailable`                       |
| A tunnel with no data either way (`-tunnel-idle`) | off     | The tunnel closes                                                 |

Only `-max-conns` and `-tunnel-idle` are flags for now. The other values
are fixed until the configuration work in Phase 2.

**Header cap.** goproxy counts the bytes it reads for each request's line
and headers and stops at the limit, the same way `http.Server` does. It
allows 4 KB of slack on top, so 64 KB is the least it accepts. Bodies,
later requests on the same connection, and tunnel bytes don't count.

**Response headers.** Once the request has been sent, the target has 30
seconds to send its response headers, `100 Continue` and other interim
responses included. A target that accepts the connection and never answers
gets `504`. The body has no total limit, as long as data keeps arriving.

**Stalls.** Every read and write that moves data gets 30 seconds, and the
clock restarts with each one, so a big download or upload is never cut
while it moves. This covers writes to the client and the target, and reads
of the request and response bodies. When one stalls:

- **While the request is being sent:** a client that stops sending its
  body, or a target that stops reading it. The client gets `502`.
  `Request.Write` wraps any error from copying the body in a type that
  hides the timeout, so goproxy can't tell it's one and answer `504`. The
  log line keeps the text: `read tcp …: i/o timeout` when the client
  stalled, `write tcp …: i/o timeout` when the target did.
- **While the response body is being copied:** the status line is already
  out, so nothing can be answered. The connection closes, and the client
  sees a body shorter than promised.
- **In a tunnel:** both connections close, so the other direction doesn't
  wait forever.

Reads in a tunnel don't get this timeout, because a quiet tunnel isn't
stalled.

**Connections.** `-max-conns` caps the clients served at once. Idle
keep-alive connections (up to 60 seconds between requests) and open tunnels
each hold a slot, and a browser with many tabs can hold dozens. A refused
client gets `503` right away, because the accept loop never waits for a
slot. A client outside `-allow` is still closed silently, before this
check. `-max-conns 0` turns the limit off, and a negative value stops the
proxy at startup.

> [!WARNING]
> A slot is taken when the connection is accepted, before `-auth` is
> checked. On a public server that relies on `-auth` alone, one host can
> open 512 connections, send nothing, and keep everyone else out with
> `503`. Use `-allow` or a firewall there, so only known clients can take a
> slot. A per-client cap is planned for Phase 2.

**Idle tunnels.** `-tunnel-idle 10m` closes a tunnel once no data has moved
in either direction for 10 minutes. Data in either direction keeps both
sides open, so a long download where the client sends nothing isn't cut.
It's off by default, because browser tabs keep tunnels open for a long
time. It takes Go durations (`90s`, `10m`, `1h`). A negative value stops
the proxy at startup.

> [!NOTE]
> When goproxy answers `431` or `503` while the client is still sending,
> the client may see "connection reset" instead of the status. Closing a
> socket that still has unread data makes the OS send a reset, and goproxy
> doesn't drain the connection first.

## Reading the log

The proxy prints one line per event: the time, the method, the target, and
then the result.

| Log text                                                                             | Meaning                                                                  |
| ------------------------------------------------------------------------------------ | ------------------------------------------------------------------------ |
| `goproxy listening on …`                                                             | The proxy started and is listening on that address                       |
| `GET http://example.com/  200  141ms`                                                | Forwarded request: status code and total time                            |
| `CONNECT example.com:443  tunnel open`                                               | Tunnel opened                                                            |
| `CONNECT example.com:443  closed  1KB↑ 6KB↓  196ms`                                  | Tunnel closed: bytes client → target (↑), target → client (↓), duration  |
| `GET http://nothere.invalid/  502  dial tcp: …`                                      | The proxy answered with an error itself (400, 502 or 504) and the reason |
| `GET http://example.com/  407  missing credentials`                                  | Rejected by `-auth`: no `Proxy-Authorization` header                     |
| `GET http://example.com/  407  invalid credentials`                                  | Rejected by `-auth`: the header is there but isn't valid                 |
| `ERROR connection from … refused: not in -allow`                                     | Closed by `-allow`: the client's address isn't in the list               |
| `CONNECT mail.example.com:25  403  CONNECT to port 25 not allowed`                   | Refused by `-connect-ports`                                              |
| `GET http://localhost:3000/  403  dial tcp 127.0.0.1:3000: … 127.0.0.1 is forbidden` | Refused by the destination policy: the resolved IP isn't public          |
| `ERROR request from … headers over 65536 bytes`                                      | Refused with `431`: request line plus headers over the limit             |
| `GET http://example.com/  504  read tcp …: i/o timeout`                              | The target didn't send its response headers within 30 seconds            |
| `ERROR connection from … refused: -max-conns 512 reached`                            | Refused with `503`: every connection slot is taken                       |
| `CONNECT example.com:443  idle 30.0s, closing`                                       | Closed by `-tunnel-idle`; the `closed` line follows                      |
| `ERROR …`                                                                            | An error not tied to one request, such as a malformed request            |

With `-v`, each forwarded request also prints four header blocks:

| Block                          | Meaning                              |
| ------------------------------ | ------------------------------------ |
| `--- request from client ---`  | Request as received from the client  |
| `--- request to target ---`    | Request as sent to the target server |
| `--- response from target ---` | Response as received from the target |
| `--- response to client ---`   | Response as sent back to the client  |

## How it works

```
client ──TCP──▶ goproxy (127.0.0.1:8080)
                  │ reads one request (http.ReadRequest)
                  ├─ CONNECT ──▶ tunnel: dial host:port,
                  │              reply "200 Connection Established",
                  │              copy bytes in both directions
                  └─ other ────▶ forward: dial the target, send the rewritten
                                 request, read the response and write it
                                 back; if the connection stays alive, read
                                 the next request
```

**Connections.** Each client connection runs in its own goroutine, with one
`bufio.Reader` for the whole connection. Between requests the client has 60
seconds to send the next one before the proxy closes the connection. With
`-allow`, a client outside the list is closed before it gets a goroutine.
When `-max-conns` clients are already connected, a new one gets `503`.

**Plain HTTP forwarding**

- Only absolute `http://` URLs are accepted, which is how clients talk to a
  proxy. Anything else gets `400`.
- The request is rewritten from absolute form (`GET http://host/path`) to
  origin form (`GET /path`), which is how you talk to a server.
- Hop-by-hop headers (`Connection`, `Proxy-Connection`, `Keep-Alive`, `TE`,
  `Upgrade`, … and any header named in `Connection`) describe a single
  connection. They are removed in both directions.
- Each request opens a new connection to the target and asks it to close
  afterwards. Interim `1xx` responses (such as `100 Continue`) are skipped.
- The connection with the client stays open (keep-alive) unless the client
  asked to close it, or the response has no `Content-Length` and isn't
  chunked. In that case only closing the connection can mark the end of the
  body.

**HTTPS tunnels (`CONNECT`)**

- The proxy dials `host:port` and replies `200 Connection Established`.
  After that it copies raw bytes without looking at them, so the TLS session
  runs end to end between the client and the server.
- The upstream copy reads from the connection's `bufio.Reader`, not the raw
  socket. Otherwise, bytes the client sent right after the `CONNECT` line
  (the start of the TLS handshake) would be lost.
- When one direction finishes, only the write half of the other side is
  closed (`CloseWrite`), so the other direction can finish sending.

**Errors and timeouts**

| Situation                                                                        | Response                              |
| -------------------------------------------------------------------------------- | ------------------------------------- |
| Malformed request, non-absolute URL, non-`http` scheme, `CONNECT` without a port | `400 Bad Request`                     |
| `CONNECT` to a port outside `-connect-ports`                                     | `403 Forbidden`                       |
| The target resolves to a non-public address or one of the host's own             | `403 Forbidden`                       |
| Target unreachable (DNS failure, connection refused, no route)                   | `502 Bad Gateway`                     |
| Dialing the target took longer than 10 seconds                                   | `504 Gateway Timeout`                 |
| Request line plus headers over 64 KB                                             | `431 Request Header Fields Too Large` |
| Every `-max-conns` slot is taken                                                 | `503 Service Unavailable`             |
| The target didn't send its response headers within 30 seconds                    | `504 Gateway Timeout`                 |
| A body stalled for 30 seconds while the request was being sent                   | `502 Bad Gateway`                     |

After any error response the proxy closes the client connection. Tunnels have
no idle limit unless `-tunnel-idle` is set, because a browser tab can keep
one open for a long time. [Limits](#limits) covers the stall timeout and what
happens when a response stalls halfway.

## Evidence

### Manual testing

**HTTPS through curl.** The proxy is started with `go run .`, and three HTTPS
requests go through it as `CONNECT` tunnels: `google.com`, `google.com.co` and
`example.com`. Each tunnel logs when it opens and when it closes, with the
bytes sent each way and the duration.

![Proxy log showing three CONNECT tunnels opening and closing](evidences/run_proxy.png)

**The curl side of the same requests.** Through the proxy,
`https://google.com.co` returns Google's `301 Moved` page and
`https://example.com` returns the Example Domain HTML.

![curl output for google.com.co and example.com through the proxy](evidences/test_proxy_curl.png)

**Windows proxy settings.** To send the browser's traffic through goproxy,
the Windows system proxy (_Settings → Network & internet → Proxy → Manual
proxy setup_) points at `localhost` on port `8080`, with no exceptions.

![Windows "Edit proxy server" dialog set to localhost, port 8080](evidences/proxy_config_windows.png)

**A real browser.** With that setting on, the browser's traffic goes through
goproxy: dozens of tunnels to GitHub, MSN, Bing and Microsoft services. For example, `github.com:443` closed after
35.4 s with 14 KB up and 157 KB down.

![Browser traffic: many CONNECT tunnels to GitHub, MSN and Bing](evidences/work_proxy.png)

![More browser traffic, including closed tunnels with byte counts](evidences/work_web.png)

**An iPhone on the same Wi-Fi.** The proxy ran under WSL2 with
`-addr 0.0.0.0:8080`, and the iPhone's Wi-Fi proxy (_Settings → Wi-Fi → (i)
→ Configure Proxy → Manual_) pointed at the PC's address on the local
network, `192.168.40.5`, port `8080`.

![iPhone "Configure Proxy" screen set to Manual, server 192.168.40.5, port 8080](evidences/config_proxy_iphone.jpeg)

Reaching WSL2 from another device took three temporary changes on Windows,
all undone after the test. WSL2's default NAT networking forwards only
Windows' `localhost` to WSL, so a `netsh interface portproxy` rule forwarded
port 8080 on the Wi-Fi address to WSL. A Windows Firewall rule allowed the
port from the local subnet only. McAfee's firewall still blocked it, so it
was off during the test.

**Traffic from the phone.** The phone's requests arrive as `CONNECT` tunnels
to Apple hosts, mostly the App Store's (`*.itunes.apple.com`,
`amp-api.apps.apple.com`, `is1-ssl.mzstatic.com`), plus `ocsp2.apple.com`
for certificate checks. For example, `downloaddispatch.itunes.apple.com:443`
closed after 859 ms with 8 KB up and 38 KB down.

![CONNECT tunnels from the iPhone to App Store and Apple hosts](evidences/traffic_from_iphone.png)

**Verbose mode and a 502.** The proxy runs with `-v` while Windows' network
connectivity check (`User-Agent: Microsoft NCSI`) sends a plain HTTP request
through it. The dump shows the headers received from the client and the
headers sent upstream: `Connection: Close` is a hop-by-hop header, so it is
removed. The target resolved only to an IPv6 address, and IPv6 isn't
available on that network, so the dial failed and the proxy answered
`502 Bad Gateway`.

![Verbose header dump and a 502 for an unreachable IPv6 target](evidences/show_verbose_message.png)

**Plain HTTP, an unreachable host, and shutdown.** This transcript is from
running `curl` against the proxy and then stopping it with `SIGINT`:

```console
$ curl -x http://127.0.0.1:18080 http://example.com/    → 200, <title>Example Domain</title>
$ curl -x http://127.0.0.1:18080 https://example.com/   → 200, <title>Example Domain</title>
$ curl -x http://127.0.0.1:18080 http://nohay.invalid/  → 502
dial tcp: lookup nohay.invalid on 10.255.255.254:53: no such host
```

```
goproxy escuchando en 127.0.0.1:18080
20:07:11 GET     http://example.com/       200  141ms
20:07:11 CONNECT example.com:443           túnel abierto
20:07:12 GET     http://nohay.invalid/     502  dial tcp: lookup nohay.invalid on 10.255.255.254:53: no such host
20:07:12 CONNECT example.com:443           cerrado  1KB↑ 6KB↓  196ms
```

On `SIGINT` (`Ctrl+C`) the process exited with status 0 in 6 ms.

**Verbose mode for a plain HTTP request.** curl sends a `Proxy-Connection`
header to the proxy. On its own it sends `Proxy-Connection: Keep-Alive`; this
run set it explicitly with
`curl -x … -H 'Proxy-Connection: keep-alive' http://example.com/`. The header
is meant only for the proxy, so it appears in the client's request and not in
the request sent to the target:

```
    --- petición del cliente ---
    Accept: */*
    Proxy-Connection: keep-alive
    User-Agent: curl/8.18.0
    --- petición al destino ---
    Accept: */*
    User-Agent: curl/8.18.0
    --- respuesta del destino ---
    Accept-Ranges: bytes
    …
    Content-Type: text/html; charset=utf-8
    …
    Server: cloudflare
    --- respuesta al cliente ---
    Accept-Ranges: bytes
    …
    Content-Type: text/html; charset=utf-8
    …
    Server: cloudflare
20:07:12 GET     http://example.com/       200  123ms
```

(Response headers are trimmed where marked with `…`. The two response blocks
were otherwise identical, because the parsed response had no hop-by-hop
headers left to remove.)

### On a server

goproxy also ran on an Ubuntu 24.04 server as a systemd service,
`goproxy.service`, so it starts at boot and keeps running in the background
with no terminal open. Its output goes to the systemd journal, and
`journalctl -u goproxy.service -f` follows it live. `systemctl stop` sends
`SIGTERM`, which goproxy handles the same way as `Ctrl+C`.

Each journal line has two timestamps: journald's, followed by the host name
and `goproxy[41981]` (the process ID), and then goproxy's own. The tunnels go
to Microsoft services (`msn.com`, `bing.com`, `office.com`), iCloud,
WhatsApp's CDN, Cloudflare and OpenAI. For example,
`browser.events.data.msn.com:443` closed after 125.8 s with 225 KB up and
11 KB down. Lines longer than the terminal wrap onto the next line.

![journalctl following goproxy.service: CONNECT tunnels to MSN, iCloud, WhatsApp, Cloudflare and OpenAI](evidences/goproxy_background_server_live.png)

### Automated tests

```sh
go test -race ./...   # ok
go vet ./...          # no output
gofmt -l .            # no output
```

[GitHub Actions](.github/workflows/ci.yml) runs the same three checks on
every push to `main` and on every pull request.

The tests run against local servers only (`httptest`, including a TLS
server for `CONNECT`), so they don't need internet access. They cover:

- **Forwarding:** `GET`, a `POST` with a large body, `chunked` responses,
  keep-alive across two requests, and hop-by-hop headers never reaching the
  target.
- **Errors:** unreachable target (`502`), dial timeout (`504`, through an
  injected dialer), and non-absolute URLs or non-`http` schemes (`400`).
- **Edge cases:** a response with neither `Content-Length` nor `chunked`,
  `Expect: 100-continue`, `HEAD` keeping the connection usable, a client
  sending `Connection: close`, and a slow body that outlives the idle
  timeout.
- **Tunnels:** HTTPS through `CONNECT`, bytes already buffered with the
  `CONNECT` line, echo in both directions, missing port (`400`), unreachable
  target (`502`), tunnels outliving the idle timeout, and the server closing
  first.
- **Connection handling:** concurrent clients, malformed requests (`400`),
  idle clients being closed, and clean shutdown when the listener closes.
- **Authentication:** validating the `-auth` value; every shape of
  `Proxy-Authorization` (missing, wrong scheme, bad base64, wrong user or
  password, the scheme in any case, a non-ASCII password); the exact `407`
  response; forwarding and `CONNECT` with and without credentials; the check
  running on every request; the header never reaching the target; and the
  password never appearing in the log.
- **Allowlist:** parsing the `-allow` value (CIDRs, bare IPv4 and IPv6
  addresses, spaces, host bits, invalid and empty entries); matching
  addresses inside and outside IPv4 and IPv6 networks, including the
  IPv4-mapped form a `0.0.0.0` listener sees; a refused client closed with
  no response and never reaching the target; the proxy accepting the next
  client after a refusal; and `-allow` combined with `-auth`.
- **Open-proxy check:** which listen addresses count as loopback
  (`127.0.0.0/8`, `::1`, the IPv4-mapped form) and which count as exposed
  (`0.0.0.0`, `::`, an empty host, LAN and private addresses), and `-auth`
  or `-allow` lifting the refusal.
- **Destination policy:** parsing the `-connect-ports` value; ports in and
  out of the list, a port written as `0443` or as a name; `CONNECT` to a
  port outside the list refused with `403` before dialing, while plain HTTP
  ignores the list; every refused address range, their IPv4-mapped forms
  and the public addresses just outside them; matching the host's own
  addresses exactly, not by network; `403` for loopback by IP and by the
  name `localhost`, for forwarding and `CONNECT`, with a body that never
  shows the resolved IP and a target that never sees a connection; and
  `-allow-private` lifting the check.
- **Limits:** the header budget (exactly at the limit, one request over it,
  a request line that never ends, the budget starting over for each
  request, bodies and tunnel bytes not counted); `504` for a target that
  never answers or sends only `100 Continue`, while a slow body still gets
  through; a stall in each direction (a target that goes quiet mid-body, a
  client that stops reading, a client that stops sending its body, a target
  that stops reading an upload, a client that stops reading a tunnel);
  slow transfers that keep moving; keep-alive connections and quiet tunnels
  not cut by the stall timeout; `-max-conns` refusing with `503`, freeing
  the slot when a client leaves, and `0` meaning no limit; and
  `-tunnel-idle` closing an idle tunnel and logging it once, while data in
  either direction, even one way only, keeps it open.

## Project layout

| File         | Responsibility                                                                                |
| ------------ | --------------------------------------------------------------------------------------------- |
| `main.go`    | Flags, the open-proxy check, listener, `Ctrl+C` / `SIGTERM` shutdown                          |
| `proxy.go`   | `Proxy` type, timeouts, dialing the target, mapping upstream errors to 403/502/504            |
| `conn.go`    | Accept loop with `-max-conns`, per-connection request loop, reading requests, error responses |
| `auth.go`    | `-auth` parsing, checking `Proxy-Authorization`, the `407` response                           |
| `allow.go`   | `-allow` parsing and checking client addresses against it                                     |
| `policy.go`  | Destination policy: `-connect-ports` and the check on each dialed IP                          |
| `forward.go` | Hop-by-hop header removal and plain HTTP forwarding                                           |
| `tunnel.go`  | `CONNECT` tunnel, bidirectional copy and `-tunnel-idle`                                       |
| `limits.go`  | Header cap (`headerLimiter`) and deadlines renewed on every read and write (`deadlineConn`)   |
| `logging.go` | Log line format                                                                               |
| `*_test.go`  | Tests for each file, plus shared helpers in `helpers_test.go`                                 |

Reading HTTP requests goes through a single function (`readRequest`), so it
can later be replaced by a hand-written parser without touching the rest.

## Scope and roadmap

Not supported yet, with the roadmap phase that plans it:

- **Inspecting HTTPS content.** Tunnels are opaque. Reading HTTPS needs a
  local certificate authority and per-host certificates (MITM). _Phase 4._
- A users file for authentication. `-auth` takes a single user today.
  _Phase 1 follow-up._
- A configuration file, configurable timeouts, structured logs, graceful
  shutdown, and a per-client connection cap. _Phase 2._
- Reusing connections to target servers, the `Via` header and WebSocket over
  `ws://`. _Phase 3._
- SOCKS5, caching, filtering, chaining to another proxy and HTTP/2.
  _Phase 5._

Out of scope: production-grade performance, HTTP/3, reverse proxy features,
and running as an open proxy. `-open` exists as an escape hatch, not as a
supported mode.

[ROADMAP.md](ROADMAP.md) has the planned order, the gaps found in the
current code, and the principles every change keeps: standard library only,
nothing inside the proxy that hides the mechanism (`http.Server`,
`http.Transport`, `http.Client`, `httputil`), and listening on `127.0.0.1`
by default.
