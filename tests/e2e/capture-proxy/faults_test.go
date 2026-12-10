package main

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	pushPath    = "/fora.v1.CatalogService/PushResources"
	pushMessage = "fora.v1.PushResourcesRequest"
	labelHeader = "X-Fora-Catalog-Source"
)

// answering stands in for the party behind the proxy: it answers every request
// it is sent 200, so a request that reaches it was forwarded, and keeps the body
// of each, so a test can tell which requests reached it.
type answering struct {
	mu     sync.Mutex
	bodies []string
}

func (a *answering) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil { // the reverse proxy sends an empty body as none
		read, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		body = read
	}
	a.mu.Lock()
	a.bodies = append(a.bodies, string(body))
	a.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{}, Request: req,
		Body: io.NopCloser(strings.NewReader("forwarded")),
	}, nil
}

func TestAFaultNamesEveryFieldOrIsRefused(t *testing.T) {
	whole := fault{Target: "exchange:8081", MessageType: pushMessage, Header: labelHeader, Value: "auto-import"}
	if err := whole.validate(); err != nil {
		t.Fatalf("a complete fault was refused: %v", err)
	}
	for name, f := range map[string]fault{
		"no target":       {MessageType: pushMessage, Header: labelHeader, Value: "auto-import"},
		"no message type": {Target: "exchange:8081", Header: labelHeader, Value: "auto-import"},
		"no header":       {Target: "exchange:8081", MessageType: pushMessage, Value: "auto-import"},
		"no value":        {Target: "exchange:8081", MessageType: pushMessage, Header: labelHeader},
	} {
		if f.validate() == nil {
			t.Errorf("%s: a fault that covers more than one sender's requests was accepted", name)
		}
	}
	holding := whole
	holding.Hold = &hold{Nth: 2, Seconds: maxHoldSeconds}
	if err := holding.validate(); err != nil {
		t.Fatalf("a complete hold was refused: %v", err)
	}
	for name, h := range map[string]hold{
		"no request":         {Seconds: 5},
		"no time":            {Nth: 2},
		"more than the most": {Nth: 2, Seconds: maxHoldSeconds + 1},
	} {
		holding.Hold = &h
		if holding.validate() == nil {
			t.Errorf("%s: the hold %+v was accepted", name, h)
		}
	}
}

// proxyUnderFault is a forwarder behind a real listener, with the control
// listener that arms its faults. The test's loopback client is the front.
type proxyUnderFault struct {
	forwarder string
	control   *httptest.Server
	book      *store
	party     *answering
}

func newProxyUnderFault(t *testing.T) proxyUnderFault {
	t.Helper()
	book := newStore(testClock(), maxRecords, maxRecordBytes)
	armed := newFaults()
	party := &answering{}
	f := newForwarder("8081", shared{
		logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), front: "127.0.0.1", book: book,
		faults: armed, callers: newCallerNames(testClock()), parties: party,
	})
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	control := httptest.NewServer(controlHandler(book, armed))
	t.Cleanup(control.Close)
	return proxyUnderFault{
		forwarder: server.Listener.Addr().String(), control: control, book: book, party: party,
	}
}

func (p proxyUnderFault) call(t *testing.T, method, path, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, p.control.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.control.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// send posts an empty body to the RPC at path on host through the forwarder,
// labelled with label when it is not empty, and returns the answer's bytes.
func (p proxyUnderFault) send(t *testing.T, path, host, label string) []byte {
	t.Helper()
	request := "POST " + path + " HTTP/1.1\r\nHost: " + host +
		"\r\nContent-Type: application/proto\r\nContent-Length: 0\r\nX-Forwarded-For: 127.0.0.1\r\n"
	if label != "" {
		request += labelHeader + ": " + label + "\r\n"
	}
	return sendRaw(t, p.forwarder, request+"Connection: close\r\n\r\n")
}

func (p proxyUnderFault) lastDropped(t *testing.T) bool {
	t.Helper()
	records := p.book.read(query{}).Records
	if len(records) == 0 {
		t.Fatal("the push was not recorded")
	}
	return records[len(records)-1].Dropped
}

func TestAnArmedFaultDropsOnlyTheRequestsItNamesUntilItIsDisarmed(t *testing.T) {
	p := newProxyUnderFault(t)
	if got := p.call(t, http.MethodPost, "/faults", `{"target":"exchange:8081"}`); got != http.StatusBadRequest {
		t.Fatalf("an incomplete fault was answered %d, want 400", got)
	}
	armBody := `{"target":"exchange:8081","message_type":"` + pushMessage +
		`","header":"x-fora-catalog-source","value":"auto-import"}`
	if got := p.call(t, http.MethodPost, "/faults", armBody); got != http.StatusCreated {
		t.Fatalf("arming the fault was answered %d, want 201", got)
	}

	if answer := p.send(t, pushPath, "EXCHANGE:8081", "auto-import"); len(answer) != 0 {
		t.Errorf("a push the fault names got %d response bytes, want the connection closed with none: %q",
			len(answer), answer)
	}
	if !p.lastDropped(t) {
		t.Error("the dropped push was not recorded as dropped")
	}
	for _, other := range []struct{ path, host, label string }{
		{pushPath, "exchange:8081", ""},
		{pushPath, "exchange:8081", "manual"},
		{pushPath, "second-seat.exchange.example", "auto-import"},
		{discoverPath, "exchange:8081", "auto-import"},
	} {
		if answer := p.send(t, other.path, other.host, other.label); !bytes.Contains(answer, []byte("forwarded")) {
			t.Errorf("a request to %s%s labelled %q is not one the fault names, yet it was not forwarded: %q",
				other.host, other.path, other.label, answer)
		}
		if p.lastDropped(t) {
			t.Errorf("a request to %s%s labelled %q was recorded as dropped", other.host, other.path, other.label)
		}
	}

	if got := p.call(t, http.MethodDelete, "/faults/1", ""); got != http.StatusNoContent {
		t.Fatalf("disarming the fault was answered %d, want 204", got)
	}
	if got := p.call(t, http.MethodDelete, "/faults/1", ""); got != http.StatusNotFound {
		t.Errorf("disarming it again was answered %d, want 404", got)
	}
	if answer := p.send(t, pushPath, "exchange:8081", "auto-import"); !bytes.Contains(answer, []byte("forwarded")) {
		t.Errorf("after the fault was disarmed, the push was not forwarded: %q", answer)
	}
}

// sendBody posts body to the push RPC on exchange:8081 through the forwarder,
// labelled as the importer's, and returns the answer's bytes. When giveUp is
// not zero, it stops reading after giveUp and closes the connection.
func (p proxyUnderFault) sendBody(t *testing.T, body string, giveUp time.Duration) []byte {
	t.Helper()
	request := "POST " + pushPath + " HTTP/1.1\r\nHost: exchange:8081\r\nContent-Type: application/proto\r\n" +
		"Content-Length: " + strconv.Itoa(len(body)) + "\r\nX-Forwarded-For: 127.0.0.1\r\n" +
		labelHeader + ": auto-import\r\nConnection: close\r\n\r\n" + body
	if giveUp == 0 {
		return sendRaw(t, p.forwarder, request)
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "tcp", p.forwarder)
	if err != nil {
		t.Fatalf("dial %s: %v", p.forwarder, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write the request: %v", err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(giveUp)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	answer, _ := io.ReadAll(conn)
	return answer
}

// forwarded is the bodies the party behind the proxy was sent, in order.
func (p proxyUnderFault) forwarded() []string {
	p.party.mu.Lock()
	defer p.party.mu.Unlock()
	return slices.Clone(p.party.bodies)
}

func TestAHoldFaultHoldsOnlyItsNthMatchUntilItsCallerGivesUpOrItsTimeIsUp(t *testing.T) {
	p := newProxyUnderFault(t)
	armBody := `{"target":"exchange:8081","message_type":"` + pushMessage +
		`","header":"x-fora-catalog-source","value":"auto-import","contains":"site-a.example",` +
		`"hold":{"nth":2,"seconds":1}}`
	if got := p.call(t, http.MethodPost, "/faults", armBody); got != http.StatusCreated {
		t.Fatalf("arming the hold was answered %d, want 201", got)
	}

	if answer := p.sendBody(t, "first page of site-a.example", 0); !bytes.Contains(answer, []byte("forwarded")) {
		t.Fatalf("the first match was not forwarded at once: %q", answer)
	}
	if answer := p.sendBody(t, "a page of site-b.example", 0); !bytes.Contains(answer, []byte("forwarded")) {
		t.Fatalf("a request without the fault's text was not forwarded at once: %q", answer)
	}
	if answer := p.sendBody(t, "second page of site-a.example", 200*time.Millisecond); len(answer) != 0 {
		t.Fatalf("the second match was answered while it was held: %q", answer)
	}
	if records := p.book.read(query{contains: "second page"}).Records; len(records) != 1 || !records[0].Held {
		t.Fatalf("the second match was not recorded as held: %+v", records)
	}
	time.Sleep(1500 * time.Millisecond) // past the hold's one second
	if answer := p.sendBody(t, "third page of site-a.example", 0); !bytes.Contains(answer, []byte("forwarded")) {
		t.Fatalf("the third match was not forwarded at once: %q", answer)
	}
	want := []string{"first page of site-a.example", "a page of site-b.example", "third page of site-a.example"}
	if got := p.forwarded(); !slices.Equal(got, want) {
		t.Fatalf("the party was sent %q, want %q: a held request whose caller gave up is never forwarded",
			got, want)
	}

	armBody = strings.Replace(armBody, `"nth":2`, `"nth":1`, 1)
	if got := p.call(t, http.MethodPost, "/faults", armBody); got != http.StatusCreated {
		t.Fatalf("arming the second hold was answered %d, want 201", got)
	}
	started := time.Now()
	answer := p.sendBody(t, "late page of site-a.example", 0)
	if waited := time.Since(started); !bytes.Contains(answer, []byte("forwarded")) || waited < time.Second {
		t.Fatalf("a held request whose caller waited was answered %q after %v, want it forwarded after 1s",
			answer, waited)
	}
}
