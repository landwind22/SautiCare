package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/egress"
	"sautihealth.com/sauti/internal/platform/emshttp"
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
	for _, args := range [][]string{{"demo"}, {"sandbox"}, {"desk"}, {"serve"}, nil} {
		var out bytes.Buffer
		if err := run(ctx, args, &out, quiet); err == nil || !strings.Contains(err.Error(), "refusing to start") || out.Len() > 0 {
			t.Errorf("%v: err = %v, output %q", args, err, out.String())
		}
	}
}

func TestWrongArgumentsGetTheUsage(t *testing.T) {
	ctx := inLab(t)
	for _, args := range [][]string{nil, {"unknown"}, {"desk", "-pace", "0"}, {"sandbox", "-every", "-1s"}, {"demo", "now"}} {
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
	for _, what := range []string{"sandbox", "desk", "serve"} {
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

// The end of an emergency takes the request back, whatever 912 answered, unless
// a unit has already brought the patient to a facility.
func TestTheEndOfAnEmergencyTakesTheRequestBack(t *testing.T) {
	places := testPlaces(t)
	for name, c := range map[string]struct {
		statuses []string
		want     int
	}{"no answer": {nil, 1}, "accepted": {[]string{"accepted"}, 1}, "accepted, then declined": {[]string{"accepted", "declined"}, 1},
		"on its way": {[]string{"dispatched"}, 1}, "done": {[]string{"dispatched", "at_facility"}, 0}} {
		p := &player{places: places, journal: &emslink.Journal{}, pace: 1}
		at := time.Now().Add(-2 * time.Hour)
		if err := errors.Join(p.begin(at), p.publish(at.Add(12*time.Minute))); err != nil {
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
		for i, status := range c.statuses {
			m := envelope(emslink.AmbulanceReported, last.Reference, at.Add(time.Duration(13+i)*time.Minute))
			m.Ambulance = &emslink.Ambulance{Status: status, RequestID: &last.AmbulanceRequest.RequestID}
			if status != "accepted" && status != "declined" {
				m.Ambulance.Unit = "TEST-AMB-1"
			}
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
		if back != c.want {
			t.Errorf("%s: taken back %d times, want %d", name, back, c.want)
		}
	}
}

// Only 912 can show that 912 has a request. A facility reads from the same address.
func TestARequestReachesOnly912(t *testing.T) {
	places := testPlaces(t)
	c, err := newCerts()
	if err != nil {
		t.Fatal(err)
	}
	conf := practice(places, "127.0.0.1:0", c, quiet)
	l, err := start(t.Context(), conf)
	if err != nil {
		t.Fatal(err)
	}
	defer l.stop()
	p := &player{places: places, journal: conf.journal, pace: 1}
	at := time.Now().Add(-2 * time.Hour)
	if err := errors.Join(p.begin(at), p.publish(at.Add(12*time.Minute))); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		who  string
		cert emshttp.TestCert
		want []bool // not given and received, after each of two requests
	}{{"the facility", c.facility, []bool{true, false, true, false}}, {"912", c.desk, []bool{false, false, false, true}}} {
		client := egress.NewClientWithTransport([]string{"127.0.0.1"}, 5*time.Second, &http.Transport{TLSClientConfig: c.client(x.cert)})
		next, got := "", []bool(nil)
		for range 2 { // the second request proves that the first page arrived
			var page emslink.Page
			res, err := client.Get(l.url + "?after=" + next)
			if err != nil {
				t.Fatal(err)
			}
			err = json.UnmarshalRead(res.Body, &page)
			_ = res.Body.Close()
			threads, _ := conf.journal.Threads()
			if err != nil || len(threads) != 1 || threads[0].RequestID == nil {
				t.Fatalf("%s: %v, %+v", x.who, err, threads)
			}
			next, got = page.Next, append(got, threads[0].NotGiven, threads[0].Received)
		}
		if !slices.Equal(got, x.want) {
			t.Errorf("while %s reads: not given and received are %v, want %v", x.who, got, x.want)
		}
	}
}

// What a push says about a request reaches the journal, also when it fails.
func TestAPushIsNotedAsItWent(t *testing.T) {
	p := &player{places: testPlaces(t), journal: &emslink.Journal{}, pace: 1}
	at := time.Now().Add(-2 * time.Hour)
	if err := errors.Join(p.begin(at), p.publish(at.Add(12*time.Minute))); err != nil {
		t.Fatal(err)
	}
	page, err := p.journal.After(t.Context(), emslink.EMS912().Reads, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	ask := page.Messages[len(page.Messages)-1]
	var taken atomic.Int64
	for _, x := range []struct {
		err                error
		notGiven, received bool
	}{{errors.New("down"), true, false}, {emslink.ErrUncertain, false, false}, {nil, false, true}} {
		n := noting{sendFunc(func(context.Context, emslink.Message) error { return x.err }), p.journal, &taken}
		if err := n.Send(t.Context(), ask); !errors.Is(err, x.err) || (taken.Load() != 0) != (x.err == nil) {
			t.Errorf("%v: err = %v, last taken %d", x.err, err, taken.Load())
		}
		if threads, _ := p.journal.Threads(); threads[0].NotGiven != x.notGiven || threads[0].Received != x.received {
			t.Errorf("%v: not given %v and received %v, want %v and %v", x.err, threads[0].NotGiven, threads[0].Received, x.notGiven, x.received)
		}
	}
}

type sendFunc func(context.Context, emslink.Message) error

func (f sendFunc) Send(ctx context.Context, m emslink.Message) error { return f(ctx, m) }

// With the values that a partner gets without any option.
func TestTheSandboxPlaysAMergeByDefault(t *testing.T) {
	p := &player{places: testPlaces(t), journal: &emslink.Journal{}, pace: sandboxPace}
	at := time.Now().Add(-time.Hour)
	if err := errors.Join(p.begin(at), p.begin(at.Add(sandboxEvery)), p.publish(at.Add(sandboxEvery+time.Minute))); err != nil {
		t.Fatal(err)
	}
	page, err := p.journal.After(t.Context(), emslink.EMS912().Reads, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(page.Messages, func(m emslink.Message) bool { return m.Incident != nil && m.Incident.MergedInto != nil }) {
		t.Error("the second call did not merge into the first")
	}
}

func TestAGazetteerWithoutAFacilityIsAnErrorAndNotAPanic(t *testing.T) {
	places := testPlaces(t)
	places.Facilities = nil
	c, err := newCerts()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(t.Context(), practice(places, "127.0.0.1:0", c, quiet)); err == nil || !strings.Contains(err.Error(), "facility") {
		t.Errorf("err = %v", err)
	}
}

// An answer that nobody confirmed may have arrived. The same decision again
// must be the same message, and nothing about an erased incident may return.
func TestAnUnconfirmedAnswerIsSentAgainAsTheSameMessage(t *testing.T) {
	var mu sync.Mutex // the server has goroutines of its own
	var got []emslink.Message
	reach := false
	d := &desk{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		m, err := emslink.Decode(data)
		if err != nil {
			t.Errorf("not a valid message: %v", err)
		}
		mu.Lock()
		got = append(got, m)
		lost := !reach
		mu.Unlock()
		if lost {
			panic(http.ErrAbortHandler) // recorded, and the answer is lost
		}
		_, _ = io.WriteString(w, `{"result":"duplicate"}`)
	}))
	defer srv.Close()
	d.url, d.client = srv.URL, srv.Client()
	seen := decision{Kind: "seen", Reference: "1234567894"}
	if r := d.decide(t.Context(), seen); r.OK || !strings.Contains(r.Problem, "may have arrived") {
		t.Errorf("a lost answer: %+v", r)
	}
	mu.Lock()
	reach = true
	mu.Unlock()
	r := d.decide(t.Context(), seen)
	mu.Lock()
	if !r.OK || len(got) != 2 || got[0].ID != got[1].ID || len(d.sent) != 1 {
		t.Errorf("again: %+v, %d messages: %v", r, len(got), got)
	}
	mu.Unlock()
	d.sent, d.erased = nil, map[incident.Reference]bool{"1234567894": true}
	if r := d.decide(t.Context(), seen); !r.OK || len(d.sent) != 0 {
		t.Errorf("an answer that arrives after the erasure is kept: %+v", d.sent)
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
	if call("POST", "/api/decide", `{"kind":"accept",`+about+`}`, &r); r.OK || !strings.Contains(r.Problem, "did not confirm") {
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
