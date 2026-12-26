package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

// inLab sets the environment, and ends a sandbox that should not have started.
func inLab(t *testing.T) context.Context {
	t.Helper()
	t.Setenv("SAUTI_ENV", "test")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestRunRefusesProduction(t *testing.T) {
	ctx := inLab(t)
	t.Setenv("SAUTI_ENV", "production")
	for _, args := range [][]string{{"demo"}, {"sandbox"}, nil} {
		var out bytes.Buffer
		if err := run(ctx, args, &out, quiet); err == nil || !strings.Contains(err.Error(), "refusing to start") || out.Len() > 0 {
			t.Errorf("%v: err = %v, output %q", args, err, out.String())
		}
	}
}

func TestDemoExchangesEveryStep(t *testing.T) {
	ctx := inLab(t)
	var out bytes.Buffer
	if err := run(ctx, []string{"demo"}, &out, quiet); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"incident.created", "status=closed", "ambulance.requested", "handover.record", "incident.acknowledged", "status=dispatched", "handover.confirmed"} {
		if n := strings.Count(out.String(), want); n != 1 {
			t.Errorf("%q appears %d times, want once:\n%s", want, n, out.String())
		}
	}
}

func TestSandboxStaysOnThisComputer(t *testing.T) {
	ctx := inLab(t)
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "localhost:0", "nonsense"} {
		if err := run(ctx, []string{"sandbox", "-addr", addr, "-dir", t.TempDir()}, io.Discard, quiet); err == nil {
			t.Errorf("the sandbox listened on %q", addr)
		}
	}
}

// The command that the sandbox prints must work with the files that it writes.
func TestSandboxServesAPartnerWithTheWrittenCertificates(t *testing.T) {
	ctx, cancel := context.WithCancel(inLab(t))
	dir := t.TempDir()
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"sandbox", "-addr", "127.0.0.1:0", "-dir", dir}, w, quiet)
		_ = w.Close()
	}()
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Fields(string(buf[:n]))
	url := text[len(text)-1]
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "ems-912.pem"), filepath.Join(dir, "ems-912-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}}}
	res, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(data), "incident.created") || !strings.Contains(string(data), "ambulance.requested") {
		t.Errorf("%d %s", res.StatusCode, data)
	}
	if st, err := os.Stat(filepath.Join(dir, "ems-912-key.pem")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the key file has mode %v (%v)", st.Mode(), err)
	}
	c.CloseIdleConnections()
	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopping: %v", err)
	}
}
