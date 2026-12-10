package main

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// maxHoldSeconds bounds how long a hold fault keeps one request, so a fault a
// test left armed by mistake cannot hold a party's request for longer.
const maxHoldSeconds = 600

// fault names requests the proxy does not forward as usual, while a test holds
// it armed: a request sent to Target (the Host as the client named it) whose
// body is a MessageType message, which carries Header with Value and, when
// Contains is set, carries Contains in its target, body, header values or
// decoded message (Record.matches), as one site's domain is in its pushes.
//
// Without Hold, the proxy records every such request, then closes the front's
// connection without an answer, which is what it does for a party it cannot
// reach, so the client gets the answer the front gives for a party that is
// down. With Hold, it forwards every such request but the Nth, and keeps the
// Nth for Hold.Seconds: a client that gives up first gets its connection
// closed without an answer, and the request is never forwarded; once the time
// is up, the request is forwarded, as to a party that answers late.
//
// Target, MessageType, Header and Value are required, so a fault never covers
// a whole host: it is one sender's one kind of request to one party, such as
// the importer's catalog pushes to one seat hostname, which only the importer
// labels.
type fault struct {
	Target      string `json:"target"`
	MessageType string `json:"message_type"`
	Header      string `json:"header"`
	Value       string `json:"value"`
	Contains    string `json:"contains,omitempty"`
	Hold        *hold  `json:"hold,omitempty"`
}

// hold is which matching request a fault holds, counted from 1, and for how
// many seconds.
type hold struct {
	Nth     int `json:"nth"`
	Seconds int `json:"seconds"`
}

var (
	errIncompleteFault = errors.New("a fault names its target, message_type, header and value")
	errBadHold         = errors.New("a hold names its nth request, from 1, and its seconds, from 1 to 600")
)

// validate refuses a fault with a required field missing, or a hold that
// names no request or no time.
func (f fault) validate() error {
	if f.Target == "" || f.MessageType == "" || f.Header == "" || f.Value == "" {
		return errIncompleteFault
	}
	if f.Hold != nil && (f.Hold.Nth < 1 || f.Hold.Seconds < 1 || f.Hold.Seconds > maxHoldSeconds) {
		return errBadHold
	}
	return nil
}

// matches reports whether rec is a request f names. The target is compared
// without case, as a Host is; the header name is compared as HTTP compares it.
func (f fault) matches(rec *Record) bool {
	if !strings.EqualFold(rec.Target, f.Target) || rec.MessageType != f.MessageType {
		return false
	}
	if f.Contains != "" && !rec.matches(f.Contains) {
		return false
	}
	name := http.CanonicalHeaderKey(f.Header)
	for _, pair := range rec.Headers {
		if pair[0] == name && pair[1] == f.Value {
			return true
		}
	}
	return false
}

// armedFault is a fault and how many requests it has matched so far.
type armedFault struct {
	fault
	matched int
}

// faults is the set of armed faults, each under the id it was armed with.
type faults struct {
	mu    sync.Mutex
	next  int64
	armed map[int64]*armedFault
}

func newFaults() *faults { return &faults{armed: make(map[int64]*armedFault)} }

// arm adds f and returns its id.
func (s *faults) arm(f fault) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	s.armed[s.next] = &armedFault{fault: f}
	return s.next
}

// disarm removes the fault armed under id, and reports whether there was one.
// A request a hold fault already holds stays held until its time is up or its
// client gives up.
func (s *faults) disarm(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.armed[id]
	delete(s.armed, id)
	return ok
}

// treatment is what the armed faults do with one request: drop it, hold it for
// a while, or neither, which forwards it at once.
type treatment struct {
	drop bool
	hold time.Duration
}

// treat counts rec against every armed fault that matches it and returns what
// they do with it: dropped when a fault without a hold matches; otherwise held
// when it is the Nth match of a hold fault, for that fault's time. A forwarder
// built with no fault set forwards everything.
func (s *faults) treat(rec *Record) treatment {
	var t treatment
	if s == nil {
		return t
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.armed {
		if !f.matches(rec) {
			continue
		}
		f.matched++
		switch {
		case f.Hold == nil:
			t.drop = true
		case f.matched == f.Hold.Nth:
			t.hold = max(t.hold, time.Duration(f.Hold.Seconds)*time.Second)
		}
	}
	if t.drop {
		t.hold = 0
	}
	return t
}
