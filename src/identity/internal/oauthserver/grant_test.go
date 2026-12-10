package oauthserver

import (
	"testing"
	"time"
)

// A code is still good at the instant it expires and refused from the next one
// on.
func TestCodeExpired_Boundary(t *testing.T) {
	t.Parallel()
	expiresAt := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		now  time.Time
		want bool
	}{
		{"before the expiry", expiresAt.Add(-time.Nanosecond), false},
		{"at the expiry", expiresAt, false},
		{"after the expiry", expiresAt.Add(time.Nanosecond), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := codeExpired(expiresAt, tc.now); got != tc.want {
				t.Errorf("codeExpired(%s, %s) = %v, want %v", expiresAt, tc.now, got, tc.want)
			}
		})
	}
}
