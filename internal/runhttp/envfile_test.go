package runhttp

import (
	"path/filepath"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// EnvOrFile is the seam that lets the OIDC client credentials arrive as mounted
// secret files instead of inline env (the e2e stack, and Docker/Kubernetes
// secrets in production). These pin the four behaviors the wiring depends on:
// inline value, file fallback, inline precedence, and a set-but-unreadable file
// failing loudly rather than resolving to empty.

func TestEnvOrFile_InlineValueUsedDirectly(t *testing.T) {
	t.Setenv("FORA_TEST_CRED", "inline-secret")

	got, err := EnvOrFile("FORA_TEST_CRED")
	if err != nil {
		t.Fatalf("envOrFile: %v", err)
	}
	if got != "inline-secret" {
		t.Fatalf("got %q, want the inline value", got)
	}
}

func TestEnvOrFile_ReadsFromFileWhenInlineEmpty(t *testing.T) {
	// A file with a trailing newline, as a shell redirect or a secret mount
	// commonly writes — the newline must be trimmed, or the credential carries a
	// stray byte and the OIDC handshake fails.
	path := testfile.Write(t, "secret", []byte("file-secret\n"))
	t.Setenv("FORA_TEST_CRED", "")
	t.Setenv("FORA_TEST_CRED_FILE", path)

	got, err := EnvOrFile("FORA_TEST_CRED")
	if err != nil {
		t.Fatalf("envOrFile: %v", err)
	}
	if got != "file-secret" {
		t.Fatalf("got %q, want the trimmed file contents", got)
	}
}

func TestEnvOrFile_InlineWinsOverFile(t *testing.T) {
	path := testfile.Write(t, "secret", []byte("file-secret"))
	t.Setenv("FORA_TEST_CRED", "inline-secret")
	t.Setenv("FORA_TEST_CRED_FILE", path)

	got, err := EnvOrFile("FORA_TEST_CRED")
	if err != nil {
		t.Fatalf("envOrFile: %v", err)
	}
	if got != "inline-secret" {
		t.Fatalf("got %q, want the inline value to win over the file", got)
	}
}

func TestEnvOrFile_EmptyWhenNeitherSet(t *testing.T) {
	t.Setenv("FORA_TEST_CRED", "")
	t.Setenv("FORA_TEST_CRED_FILE", "")

	got, err := EnvOrFile("FORA_TEST_CRED")
	if err != nil {
		t.Fatalf("envOrFile: %v", err)
	}
	if got != "" {
		t.Fatalf("got %q, want empty when neither the var nor its _FILE is set", got)
	}
}

func TestEnvOrFile_UnreadableFileIsAnError(t *testing.T) {
	// A configured-but-missing secret file must fail startup, not degrade to an
	// empty credential that then surfaces as a confusing OIDC error later.
	t.Setenv("FORA_TEST_CRED", "")
	t.Setenv("FORA_TEST_CRED_FILE", filepath.Join(t.TempDir(), "does-not-exist"))

	if _, err := EnvOrFile("FORA_TEST_CRED"); err == nil {
		t.Fatal("envOrFile returned no error for an unreadable _FILE")
	}
}

// A setting that names a binary or multi-line file gets its bytes unchanged. A
// setting that is unset or holds only whitespace reads nothing. The error for a
// file it cannot read names the setting once, in front of the read's error.
func TestEnvFile(t *testing.T) {
	const content = " first line\n\xff\xfe second line \n"
	t.Setenv("FORA_TEST_FILE", testfile.Write(t, "secret", []byte(content)))
	got, err := EnvFile("FORA_TEST_FILE")
	if err != nil || string(got) != content {
		t.Fatalf("EnvFile = %q, %v", got, err)
	}

	t.Setenv("FORA_TEST_FILE", "")
	if got, err := EnvFile("FORA_TEST_FILE"); got != nil || err != nil {
		t.Fatalf("EnvFile unset = %q, %v; want nil, nil", got, err)
	}

	t.Setenv("FORA_TEST_FILE", " \t")
	if got, err := EnvFile("FORA_TEST_FILE"); got != nil || err != nil {
		t.Fatalf("EnvFile whitespace = %q, %v; want nil, nil", got, err)
	}

	absent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("FORA_TEST_FILE", absent)
	want := "FORA_TEST_FILE: open " + absent + ": no such file or directory"
	if _, err := EnvFile("FORA_TEST_FILE"); err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}
