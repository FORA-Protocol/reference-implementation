package tigerbeetle

import "testing"

// TestReasonToken pins the refund audit token: empty → 0, non-empty → a stable
// non-zero value, distinct reasons → distinct tokens.
func TestReasonToken(t *testing.T) {
	if got := ReasonToken(""); got != 0 {
		t.Errorf(`ReasonToken("") = %d, want 0`, got)
	}
	d := ReasonToken("dispute")
	if d == 0 {
		t.Error(`ReasonToken("dispute") = 0, want non-zero`)
	}
	if ReasonToken("dispute") != d {
		t.Error("ReasonToken must be deterministic")
	}
	if ReasonToken("fraud") == d {
		t.Error("distinct reasons must yield distinct tokens")
	}
}

// TestSeatToken pins the hold's token of a derivation scope: the empty scope
// is 0, which is also the token of every hold created before holds carried
// one, and a scope is the first 8 bytes of its sha256, read big-endian. The
// scope holds the process prefix and the seat namespace, so the same namespace
// under two process prefixes has two tokens.
func TestSeatToken(t *testing.T) {
	for _, tc := range []struct {
		scope string
		want  uint64
	}{
		{Scope("", ""), 0},
		{Scope("", "tenant-x:"), 17935800137948740853},
		{Scope("e2e:", "tenant-x:"), 17113289580424014017},
	} {
		if got := SeatToken(tc.scope); got != tc.want {
			t.Errorf("SeatToken(%q) = %d, want %d", tc.scope, got, tc.want)
		}
	}
}

// TestScope pins the derivation scope: the process prefix alone for the empty
// namespace, and the process prefix, a NUL byte and the namespace otherwise.
func TestScope(t *testing.T) {
	for _, tc := range []struct{ prefix, namespace, want string }{
		{"", "", ""},
		{"e2e:", "", "e2e:"},
		{"", "tenant-x:", "\x00tenant-x:"},
		{"e2e:", "tenant-x:", "e2e:\x00tenant-x:"},
	} {
		if got := Scope(tc.prefix, tc.namespace); got != tc.want {
			t.Errorf("Scope(%q, %q) = %q, want %q", tc.prefix, tc.namespace, got, tc.want)
		}
	}
}
