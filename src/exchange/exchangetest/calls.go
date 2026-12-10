//go:build integration

package exchangetest

import (
	"net/http"
	"sync"
)

// Call is one request the Exchange received: the Host it named and its path.
type Call struct {
	Host string
	Path string
}

// callLog records every request the Exchange receives, so a test can say which
// hostname a client called it under.
type callLog struct {
	mu    sync.Mutex
	calls []Call
}

func (l *callLog) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.calls = append(l.calls, Call{Host: r.Host, Path: r.URL.Path})
		l.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

// Calls is every request the Exchange has received so far, in order.
func (e *Exchange) Calls() []Call {
	e.calls.mu.Lock()
	defer e.calls.mu.Unlock()
	return append([]Call(nil), e.calls.calls...)
}
