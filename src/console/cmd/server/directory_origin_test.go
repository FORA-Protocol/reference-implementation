package main

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
)

// The directory origin is CONSOLE_DIRECTORY_ORIGIN, or CONSOLE_PUBLIC_ORIGIN
// when that is unset, and either is refused unless it is an https origin.
func TestDirectoryOriginRefusalNeverRepeatsTheValue(t *testing.T) {
	t.Setenv("CONSOLE_DIRECTORY_ORIGIN", "")
	t.Setenv("CONSOLE_PUBLIC_ORIGIN", "https://console.example")
	if got, err := directoryOriginFromEnv(); got != "https://console.example" || err != nil {
		t.Fatalf("default: directoryOriginFromEnv() = %q, %v; want the public origin", got, err)
	}
	for _, env := range []struct{ name, value string }{
		{"CONSOLE_DIRECTORY_ORIGIN", "http://console.example"},
		{"CONSOLE_DIRECTORY_ORIGIN", "https://u:" + runhttptest.RefusedPassword + "@console.example"},
		{"CONSOLE_PUBLIC_ORIGIN", "https://u:" + runhttptest.RefusedPassword + "@console.example"},
	} {
		t.Setenv("CONSOLE_DIRECTORY_ORIGIN", "")
		t.Setenv("CONSOLE_PUBLIC_ORIGIN", "https://console.example")
		t.Setenv(env.name, env.value)
		_, err := directoryOriginFromEnv()
		runhttptest.AssertRefusedNamingOnly(t, err, "CONSOLE_DIRECTORY_ORIGIN", env.value, runhttptest.RefusedPassword)
	}
}
