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
	"os/exec"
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
	for want, times := range map[string]int{"incident.created": 1, "status=closed": 1, "ambulance.requested": 2, "ambulance.request_withdrawn": 1,
		"handover.record": 1, "incident.erasure_requested": 2, // one to each partner
		"incident.acknowledged": 1, "status=dispatched unit=": 1, "handover.confirmed": 1} {
		if n := strings.Count(out.String(), want); n != times {
			t.Errorf("%q appears %d times, want %d:\n%s", want, n, times, out.String())
		}
	}
}

func TestSandboxStaysOnThisComputer(t *testing.T) {
	ctx := inLab(t)
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "localhost:0", "127.0.0.2:0", "nonsense"} {
		if err := run(ctx, []string{"sandbox", "-addr", addr, "-dir", t.TempDir()}, io.Discard, quiet); err == nil {
			t.Errorf("the sandbox listened on %q", addr)
		}
	}
}

// The command that the sandbox prints must work with the files that it writes.
func TestSandboxServesAPartnerWithTheWrittenCertificates(t *testing.T) {
	ctx, cancel := context.WithCancel(inLab(t))
	dir := filepath.Join(t.TempDir(), "it's a dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "ems-912-key.pem")
	if err := os.WriteFile(key, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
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
	if _, err := exec.LookPath("curl"); err == nil {
		cmd := string(buf[strings.Index(string(buf[:n]), "curl "):n])
		if out, err := exec.CommandContext(ctx, "sh", "-c", strings.TrimSpace(cmd)+" -sS -m 5").CombinedOutput(); err != nil || !strings.Contains(string(out), "incident.created") {
			t.Errorf("the printed command failed: %v %s", err, out)
		}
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
