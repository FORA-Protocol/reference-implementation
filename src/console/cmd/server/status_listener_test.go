package main

import (
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"testing"
	"time"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/httptesttls"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// TestStatusListenerServesTLSOnly pins the status listener's transport. An
// empty CONSOLE_STATUS_ADDR still turns it off.
func TestStatusListenerServesTLSOnly(t *testing.T) {
	t.Setenv("CONSOLE_STATUS_ADDR", "")
	boot, err := loadBootSettings()
	if err != nil {
		t.Fatalf("an empty CONSOLE_STATUS_ADDR: %v", err)
	}
	if ln, err := statusListener(t.Context(), boot); ln != nil || err != nil {
		t.Fatalf("an empty CONSOLE_STATUS_ADDR: listener %v, err %v; want neither", ln, err)
	}

	certFile, keyFile := writeServerCertificate(t)
	t.Setenv("CONSOLE_STATUS_ADDR", "127.0.0.1:0")
	t.Setenv("CONSOLE_STATUS_TLS_CERT_FILE", certFile)
	t.Setenv("CONSOLE_STATUS_TLS_KEY_FILE", keyFile)
	boot, err = loadBootSettings()
	if err != nil {
		t.Fatalf("loadBootSettings: %v", err)
	}
	ln, err := statusListener(t.Context(), boot)
	if err != nil {
		t.Fatalf("statusListener: %v", err)
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	addr := ln.Addr().String()

	resp, err := httptesttls.Client(5 * time.Second).Do(getRequest(t, "https://"+addr+"/tenants"))
	if err != nil {
		t.Fatalf("https: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("https: status %d, want 200", resp.StatusCode)
	}
	if resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(getRequest(t, "http://"+addr+"/tenants")); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("plain http was answered 200")
		}
	}
}

// getRequest is a GET of url bound to the test's context.
func getRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// writeServerCertificate writes the httptest certificate and its key as PEM
// files, and returns their paths.
func writeServerCertificate(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(httptesttls.ServerCertificate().PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return httptesttls.CAFile(t),
		testfile.Write(t, "status.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}
