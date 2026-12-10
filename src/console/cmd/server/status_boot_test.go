package main

import (
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// TestBoot_RefusesAStatusListenerWithoutACertificate drives the console's own
// main() with CONSOLE_STATUS_TLS_CERT_FILE and CONSOLE_STATUS_TLS_KEY_FILE
// unset, and with files that hold no certificate. The status listener serves
// TLS only, so each boot must stop with console.exit naming both settings,
// before it connects to anything: no CONSOLE_DSN is set, so a boot that got past
// the certificate would stop on the database instead. With the certificate the
// same boot gets past it and stops on the database, which shows the refusal is
// the certificate's.
func TestBoot_RefusesAStatusListenerWithoutACertificate(t *testing.T) {
	t.Parallel()
	notPEM := testfile.Write(t, "status.pem", []byte("not a certificate\n"))
	boot := consoleBoot(t)
	for name, file := range map[string]string{"unset": "", "files with no certificate": notPEM} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testutil.AssertRefusedBeforeDatabase(t, boot,
				testutil.Refusal{Named: []string{"CONSOLE_STATUS_TLS_CERT_FILE", "CONSOLE_STATUS_TLS_KEY_FILE"}},
				"CONSOLE_STATUS_TLS_CERT_FILE="+file, "CONSOLE_STATUS_TLS_KEY_FILE="+file)
		})
	}
	testutil.AssertStoppedAtDatabase(t, boot)
}
