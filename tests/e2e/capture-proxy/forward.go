package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"syscall"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp"
)

const (
	// dialTimeout bounds connecting to a party. A party that is down refuses at
	// once; this only cuts short a dial that hangs.
	dialTimeout = 10 * time.Second
	// idleUpstreamTimeout closes a pooled connection to a party that sat unused,
	// so a restarted party is not dialled on a connection it already dropped.
	idleUpstreamTimeout = 30 * time.Second
	// maxIdlePerParty bounds the pooled connections kept open to one party.
	maxIdlePerParty = 16
)

// forwardingHeaders are the headers httputil.ReverseProxy strips from the
// outbound request before Rewrite runs. The TLS front sets the X-Forwarded ones,
// and a party behind it reads them as it would behind a deployment's front: the
// services that trust X-Forwarded-Proto verify a signature against the https URL
// the client used. So rewrite puts back every one as the front sent it.
var forwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}

// errLoop refuses a dial to this container itself: a Host naming the proxy
// would otherwise forward to itself without end.
var errLoop = errors.New("capture-proxy: the request names this proxy itself")

// forwarder records each request that reaches one listening port and forwards it
// to the party its Host names, on the same port: the TLS front sends each party's
// requests to the listener for the port that party serves on.
type forwarder struct {
	port string
	shared
	proxy *httputil.ReverseProxy
}

// shared is what every listener's forwarder uses: where requests go, the one
// caller it takes requests from, the record they are written to, the faults
// armed on the control listener, the caller-name cache and the transport to
// the parties.
type shared struct {
	logger  *slog.Logger
	routes  routes
	front   string
	book    *store
	faults  *faults
	callers *callerNames
	parties http.RoundTripper
}

// newForwarder builds the forwarder for one listening port.
func newForwarder(port string, deps shared) *forwarder {
	f := &forwarder{port: port, shared: deps}
	f.proxy = &httputil.ReverseProxy{
		Rewrite:   f.rewrite,
		Transport: deps.parties,
		// A party that cannot be reached gets the caller no answer at all, the
		// way the caller would have seen it without the proxy.
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { closeWithoutAnswer(w) },
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	return f
}

// ServeHTTP records the request with its body bytes, then forwards it unchanged.
// A request that did not come from the TLS front is refused unrecorded: its
// forwarding headers name a scheme and a caller nobody vouched for. The refusal
// is logged with the caller and the configured front. A request an armed
// fault drops is recorded as dropped, logged, and not forwarded: the front's
// connection is closed without an answer, as for a party that cannot be reached.
// A request an armed fault holds is recorded as held and kept for the fault's
// time. If the front gives up first, its connection is closed without an answer
// and the request is never forwarded; otherwise the request is forwarded once
// the time is up. Either end is logged.
func (f *forwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if caller := peerAddress(r.RemoteAddr); caller != f.front {
		f.logger.Warn("capture-proxy.refused", "caller", caller, "front", f.front, "host", r.Host)
		closeWithoutAnswer(w)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		closeWithoutAnswer(w)
		return
	}
	rec := f.record(r.Context(), r, body)
	treated := f.faults.treat(&rec)
	rec.Dropped, rec.Held = treated.drop, treated.hold > 0
	f.book.add(rec)
	if rec.Dropped {
		f.logger.Info("capture-proxy.dropped", "host", r.Host, "message_type", rec.MessageType)
		closeWithoutAnswer(w)
		return
	}
	if rec.Held {
		forwarded := waitOut(r.Context(), treated.hold)
		f.logger.Info("capture-proxy.held", "host", r.Host, "message_type", rec.MessageType,
			"seconds", treated.hold.Seconds(), "forwarded", forwarded)
		if !forwarded {
			closeWithoutAnswer(w)
			return
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	f.proxy.ServeHTTP(w, r)
}

// waitOut waits for d and reports true, or reports false as soon as ctx ends
// first, which is the caller giving up on the request.
func waitOut(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// rewrite addresses the outbound request to the party its Host names, over plain
// http. The path, the query, the Host and every end-to-end header stay as they
// arrived, the front's forwarding headers included.
func (f *forwarder) rewrite(pr *httputil.ProxyRequest) {
	pr.Out.URL.Scheme = "http"
	pr.Out.URL.Host = net.JoinHostPort(f.routes.upstreamHost(hostOnly(pr.In.Host)), f.port)
	pr.Out.Host = pr.In.Host
	for _, name := range forwardingHeaders {
		if values, ok := pr.In.Header[name]; ok {
			pr.Out.Header[name] = slices.Clone(values)
		}
	}
}

// record describes the request as the client sent it to the front.
func (f *forwarder) record(ctx context.Context, r *http.Request, body []byte) Record {
	address := forwarded(r.Header, "X-Forwarded-For")
	messageType, message, problem := decode(r.URL.Path, r.Header.Get("Content-Type"),
		r.Header.Get("Content-Encoding"), body)
	return Record{
		Scheme:        runhttp.ForwardedProto(r.Header.Get("X-Forwarded-Proto")),
		Target:        r.Host,
		CallerAddress: address,
		CallerNames:   f.callers.lookup(ctx, address),
		Method:        r.Method,
		Path:          r.RequestURI,
		Headers:       headerPairs(r.Header),
		Body:          body,
		MessageType:   messageType,
		Message:       message,
		DecodeProblem: problem,
	}
}

// forwarded is the client's address as the front reports it in the forwarding
// header name (X-Forwarded-For): the last entry of the last line, the one the
// front itself added. The scheme is read as the platform reads it instead
// (runhttp.ForwardedProto), whose contract has the front replace that header.
func forwarded(h http.Header, name string) string {
	values := h.Values(name)
	if len(values) == 0 {
		return ""
	}
	entries := strings.Split(values[len(values)-1], ",")
	return strings.TrimSpace(entries[len(entries)-1])
}

// peerAddress is the address a connection came from, read as every trusted-peer
// check in the stack reads it: the host of host:port, without the IPv4-mapped
// IPv6 prefix. testdata/trusted-peer-vectors.json states the rule.
func peerAddress(remoteAddr string) string {
	return strings.TrimPrefix(hostOnly(remoteAddr), "::ffff:")
}

// hostOnly is the host of a host[:port] value.
func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

// headerPairs lists every header value as a name and value pair, sorted by name.
// A field repeated on the wire keeps its values in the order they arrived.
func headerPairs(h http.Header) [][2]string {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	slices.Sort(names)
	var pairs [][2]string
	for _, name := range names {
		for _, value := range h[name] {
			pairs = append(pairs, [2]string{name, value})
		}
	}
	return pairs
}

// closeWithoutAnswer drops the caller's connection without writing a response.
func closeWithoutAnswer(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if tcp, isTCP := conn.(*net.TCPConn); isTCP {
		_ = tcp.SetLinger(0)
	}
	_ = conn.Close()
}

// upstreamTransport dials the parties by the names the network's DNS gives them.
// It never asks for compression and never decompresses, so an answer reaches
// the caller in the encoding the party chose.
func upstreamTransport(self map[string]bool) *http.Transport {
	dialer := &net.Dialer{
		Timeout: dialTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			if self[hostOnly(address)] {
				return errLoop
			}
			return nil
		},
	}
	return &http.Transport{
		DialContext:         dialer.DialContext,
		DisableCompression:  true,
		MaxIdleConnsPerHost: maxIdlePerParty,
		IdleConnTimeout:     idleUpstreamTimeout,
	}
}

// ownAddresses is every address this container holds, loopback included.
func ownAddresses() (map[string]bool, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	self := make(map[string]bool, len(addrs))
	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok {
			self[ipnet.IP.String()] = true
		}
	}
	return self, nil
}
