package gatefixtures

import (
	"crypto/tls"
	"math/rand"
	"time"
)

// Each function below carries a directive that its tool is configured to treat
// as inert, on a violation the gate requires to keep firing. If a setting that
// makes the directive inert is removed, the violation stops firing and the gate
// fails.

// NosecTLS skips TLS verification under a #nosec comment, which gosec's nosec
// setting makes inert.
func NosecTLS() *tls.Config {
	return &tls.Config{InsecureSkipVerify: true} // #nosec G402
}

// DisabledRandom draws from math/rand under a //gosec:disable comment, which the
// same setting makes inert.
func DisabledRandom() int {
	return rand.Int() //gosec:disable G404
}

// PermittedClock reads the wall clock under a //permit: comment, which
// golangci-lint's forbidigo integration ignores.
func PermittedClock() time.Time {
	return time.Now() //permit:time.Now
}
