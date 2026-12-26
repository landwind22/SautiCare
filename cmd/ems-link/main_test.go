package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/egress"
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
	for _, args := range [][]string{{"demo"}, {"sandbox"}, {"desk"}, nil} {
		var out bytes.Buffer
		if err := run(ctx, args, &out, quiet); err == nil || !strings.Contains(err.Error(), "refusing to start") || out.Len() > 0 {
			t.Errorf("%v: err = %v, output %q", args, err, out.String())
		}
	}
}

func TestWrongArgumentsGetTheUsage(t *testing.T) {
	ctx := inLab(t)
	for _, args := range [][]string{nil, {"serve"}, {"desk", "-pace", "0"}, {"sandbox", "-every", "-1s"}, {"demo", "now"}} {
		if err := run(ctx, args, io.Discard, quiet); err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestDemoShowsEveryMessage(t *testing.T) {
	ctx := inLab(t)
	var out bytes.Buffer
	if err := run(ctx, []string{"demo"}, &out, quiet); err != nil {
		t.Fatal(err)
	}
	for typ := range emslink.BodyOf {
		if !strings.Contains(out.String(), string(typ)) {
			t.Errorf("no %s", typ)
		}
	}
	if n := strings.Count(out.String(), "status=dispatched"); n != 1 {
		t.Errorf("a message that was sent twice is there %d times", n)
	}
	before, after, _ := strings.Cut(out.String(), "Later")
	if !strings.Contains(before, "merged into") || strings.Contains(after, "incident.updated") || strings.Count(after, "incident.erasure_requested") != 2 {
		t.Errorf("the merge or the erasure is missing:\n%s", out.String())
	}
}

func TestNothingListensForOthers(t *testing.T) {
	ctx := inLab(t)
	for _, what := range []string{"sandbox", "desk"} {
		for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "localhost:0", "127.0.0.2:0", "nonsense"} {
			if err := run(ctx, []string{what, "-addr", addr, "-dir", t.TempDir()}, io.Discard, quiet); err == nil {
				t.Errorf("the %s listened on %q", what, addr)
			}
		}
	}
}

// begin runs a command until the test ends and gives the text that it prints.
func begin(t *testing.T, ctx context.Context, args ...string) (text string, stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := run(ctx, args, w, quiet)
		_ = w.CloseWithError(io.EOF)
		done <- err
	}()
	buf := make([]byte, 4096)
	n, err := r.Read(buf)
	if err != nil {
		t.Fatalf("%v printed nothing: %v", args, <-done)
	}
	return string(buf[:n]), func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("stopping %v: %v", args, err)
		}
	}
}

// The command that the sandbox prints must work with the files that it writes,
// and go on working after the sandbox starts again.
func TestSandboxServesAPartnerWithTheWrittenCertificates(t *testing.T) {
	ctx := inLab(t)
	dir := filepath.Join(t.TempDir(), "it's a dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "ems-912-key.pem")
	if err := os.WriteFile(key, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var client *http.Client
	for range 2 {
		text, stop := begin(t, ctx, "sandbox", "-addr", "127.0.0.1:0", "-dir", dir, "-pace", "100000")
		time.Sleep(300 * time.Millisecond) // the emergency runs its course
		if _, err := exec.LookPath("curl"); err == nil {
			cmd := strings.TrimSpace(text[strings.Index(text, "curl "):]) + " -sS -m 5"
			if out, err := exec.CommandContext(ctx, "sh", "-c", cmd).CombinedOutput(); err != nil || !strings.Contains(string(out), `"as_of"`) {
				t.Errorf("the printed command failed: %v %s", err, out)
			}
		}
		if client == nil {
			cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "ems-912.pem"), key)
			if err != nil {
				t.Fatal(err)
			}
			ca, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
			if err != nil {
				t.Fatal(err)
			}
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM(ca)
			client = egress.NewClientWithTransport([]string{"127.0.0.1"}, 5*time.Second,
				&http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}})
		}
		fields := strings.Fields(text)
		res, err := client.Get(fields[len(fields)-1])
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("status %d", res.StatusCode)
		}
		client.CloseIdleConnections()
		stop()
	}
	if st, err := os.Stat(key); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("the key file has mode %v (%v)", st.Mode(), err)
	}
}

// A request that 912 has answered is not taken back when the emergency ends.
func TestTheSandboxTakesBackOnlyARequestThatNobodyAnswered(t *testing.T) {
	places := testPlaces(t)
	for _, status := range []string{"", "accepted", "declined"} {
		p := &player{places: places, journal: &emslink.Journal{}, pace: 1}
		at := time.Now().Add(-2 * time.Hour)
		if err := p.begin(at); err != nil {
			t.Fatal(err)
		}
		if err := p.publish(at.Add(12 * time.Minute)); err != nil {
			t.Fatal(err)
		}
		reads := emslink.EMS912().Reads
		page, err := p.journal.After(t.Context(), reads, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		last := page.Messages[len(page.Messages)-1]
		if last.AmbulanceRequest == nil {
			t.Fatalf("the last message is %s, want the request", last.Type)
		}
		if status != "" {
			m := envelope(emslink.AmbulanceReported, last.Reference, at.Add(13*time.Minute))
			m.Ambulance = &emslink.Ambulance{Status: status, RequestID: &last.AmbulanceRequest.RequestID}
			if _, err := p.journal.Record(t.Context(), "ems-912", reads, m); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.publish(at.Add(45 * time.Minute)); err != nil {
			t.Fatal(err)
		}
		page, err = p.journal.After(t.Context(), reads, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		back := 0
		for _, m := range page.Messages {
			if m.Withdrawal != nil {
				back++
			}
		}
		if want := map[string]int{"": 1, "accepted": 0, "declined": 1}[status]; back != want {
			t.Errorf("answer %q: taken back %d times, want %d", status, back, want)
		}
	}
}

func testPlaces(t *testing.T) location.File {
	t.Helper()
	raw, err := os.ReadFile("../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f, err := location.ParseFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestTheDeskWorksOverTheContract(t *testing.T) {
	ctx := inLab(t)
	text, stop := begin(t, ctx, "desk", "-addr", "127.0.0.1:0", "-pace", "600")
	defer stop()
	fields := strings.Fields(text)
	url := fields[len(fields)-1]
	call := func(method, path, body string, into any) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, url+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if into != nil {
			if err := json.UnmarshalRead(res.Body, into); err != nil {
				t.Fatal(err)
			}
		}
		return res.StatusCode
	}
	var st deskState
	var asked emslink.Message
	for asked.AmbulanceRequest == nil {
		if ctx.Err() != nil {
			t.Fatal("no ambulance request came")
		}
		time.Sleep(100 * time.Millisecond)
		call("GET", "/api/state", "", &st)
		for _, m := range st.Messages {
			if m.AmbulanceRequest != nil {
				asked = m
			}
		}
	}
	if len(st.Sent) != 0 {
		t.Fatalf("the desk answered by itself: %+v", st.Sent)
	}
	about := `"reference":"` + string(asked.Reference) + `","request_id":"` + asked.AmbulanceRequest.RequestID.String() + `"`
	for body, ok := range map[string]bool{
		`{"kind":"accept",` + about + `}`: true,
		`{"kind":"unit","unit":"TEST-AMB-1","status":"dispatched","minutes":20,` + about + `}`: true,
		`{"kind":"unit","unit":"0772123456","status":"dispatched",` + about + `}`:              false,
		`{"kind":"accept","reference":"1234567894"}`:                                           false,
		`{"kind":"other",` + about + `}`:                                                       false,
		`{"note":"call the husband",` + about + `}`:                                            false,
	} {
		var r reply
		if call("POST", "/api/decide", body, &r); r.OK != ok || (!ok && r.Problem == "") {
			t.Errorf("%s: %+v", body, r)
		}
	}
	var r reply
	call("POST", "/api/link", `{"cut":true}`, &r)
	if call("POST", "/api/decide", `{"kind":"accept",`+about+`}`, &r); r.OK || !strings.Contains(r.Problem, "nothing was sent") {
		t.Errorf("an answer without a link: %+v", r)
	}
	call("GET", "/api/state", "", &st)
	if !st.Cut || len(st.Sent) != 2 {
		t.Errorf("cut %v, %d answers sent, want 2", st.Cut, len(st.Sent))
	}
}

// Another page in the same browser must not reach the desk.
func TestTheDeskAnswersOnlyItsOwnPage(t *testing.T) {
	h, err := (&desk{}).handler("127.0.0.1:1", quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path, host, origin, contentType string
		want                                    int
	}{
		{"GET", "/", "127.0.0.1:1", "", "", 200},
		{"GET", "/desk.js", "127.0.0.1:1", "", "", 200},
		{"GET", "/api/state", "evil.example", "", "", 403},
		{"POST", "/api/link", "127.0.0.1:1", "https://evil.example", "application/json", 403},
		{"POST", "/api/link", "127.0.0.1:1", "", "text/plain", 400},
		{"POST", "/api/link", "127.0.0.1:1", "http://127.0.0.1:1", "application/json", 200},
		{"GET", "/main.go", "127.0.0.1:1", "", "", 404},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"cut":false}`))
		req.Host = c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		req.Header.Set("Content-Type", c.contentType)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.want || !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%+v: %d", c, w.Code)
		}
	}
}
