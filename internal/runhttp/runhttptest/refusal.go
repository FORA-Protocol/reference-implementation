// Package runhttptest holds the assertions the tests of an origin-setting boot
// refusal (runhttp.CheckHTTPSOriginSetting, runhttp.HTTPSOriginOfSetting) make,
// on the error itself or on what a refused boot wrote to its log.
package runhttptest

import (
	"strings"
	"testing"
)

// RefusedPassword is the password a test plants in a refused value, and then
// passes as a secret the refusal must not repeat.
const RefusedPassword = "hunter2"

// AssertRefusedNamingOnly fails tb unless err refuses the setting named setting,
// names it, and repeats neither value nor any of secrets. A refused value may
// carry a password, and a boot refusal is written to the log.
func AssertRefusedNamingOnly(tb testing.TB, err error, setting, value string, secrets ...string) {
	tb.Helper()
	if err == nil {
		tb.Errorf("%s=%q accepted", setting, value)
		return
	}
	AssertRefusalTextNamesOnly(tb, err.Error(), setting, value, secrets...)
}

// AssertRefusalTextNamesOnly fails tb unless text, a refusal or the log of a
// refused boot, names setting and contains neither value nor any of secrets.
func AssertRefusalTextNamesOnly(tb testing.TB, text, setting, value string, secrets ...string) {
	tb.Helper()
	if !strings.Contains(text, setting) {
		tb.Errorf("refusal of %s=%q does not name the setting: %s", setting, value, text)
	}
	for _, s := range append([]string{value}, secrets...) {
		if s != "" && strings.Contains(text, s) {
			tb.Errorf("refusal of %s=%q repeats %q: %s", setting, value, s, text)
		}
	}
}
