package emshttp

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/egress"
)

type rig struct {
	t             *testing.T
	ca            *TestCA
	srv           *httptest.Server
	api           *Server
	journal       *emslink.Journal
	desk, clinic  TestCert
	other         TestCert
	partners      map[string]emslink.Partner
	server        TestCert
	handover      uuid.UUID
	places        location.File
	ref           incident.Reference
	incidentCount int
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	raw := must[[]byte](t)(os.ReadFile("../../../config/gated/gazetteer.yaml"))
	places := must[location.File](t)(location.ParseFile(raw))
	events := must[[]incident.Event](t)(emslink.Sample{Places: places, Severity: incident.SevRed, Start: time.Now().Add(-time.Hour)}.Events())
	ms := must[[]emslink.Message](t)(emslink.Builder{Share: []incident.Severity{incident.SevRed}, Places: func(string) (location.File, bool) { return places, true }}.Messages(events))
	ms = slices.DeleteFunc(ms, func(m emslink.Message) bool { return m.Handover != nil }) // the rig has one of its own
	r := &rig{t: t, ca: must[*TestCA](t)(NewTestCA()), journal: &emslink.Journal{}, ref: ms[0].Reference, incidentCount: len(ms)}
	handover := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: emslink.HandoverRecorded, Reference: r.ref, OccurredAt: time.Now(),
		Handover: &emslink.Handover{FacilityID: places.Facilities[0].ID, Severity: incident.SevRed, Category: "obstetric", AgeBand: "age_18_59"}}
	r.handover = handover.ID
	if err := r.journal.Publish(append(ms, handover)...); err != nil {
		t.Fatal(err)
	}
	r.desk, r.clinic = must[TestCert](t)(r.ca.Issue("desk")), must[TestCert](t)(r.ca.Issue("clinic"))
	r.other = must[TestCert](t)(r.ca.Issue("other"))
	r.places = places
	r.api = &Server{Feed: r.journal, Inbox: r.journal, Places: func() location.File { return places }, Log: slog.New(slog.DiscardHandler)}
	r.partners = map[string]emslink.Partner{Pin(r.desk.TLS.Leaf): emslink.EMS912(), Pin(r.clinic.TLS.Leaf): emslink.Facility("clinic", places.Facilities[0].ID), Pin(r.other.TLS.Leaf): emslink.Facility("other", places.Facilities[1].ID)}
	r.api.SetPartners(r.partners)
	r.srv = httptest.NewUnstartedServer(r.api.Handler())
	r.srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	r.server = must[TestCert](t)(r.ca.Issue("sauti"))
	r.srv.TLS = TLSConfig(r.server.TLS, r.ca.Pool())
	r.srv.StartTLS()
	t.Cleanup(r.srv.Close)
	return r
}

func (r *rig) conf(certs ...tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: r.ca.Pool(), Certificates: certs, MinVersion: tls.VersionTLS12}
}

func testClient(conf *tls.Config) *http.Client {
	return egress.NewClientWithTransport([]string{"127.0.0.1"}, 5*time.Second, &http.Transport{TLSClientConfig: conf})
}

type answer struct {
	Status   int
	Header   http.Header
	Code     string            `json:"code"`
	Result   string            `json:"result"`
	Next     string            `json:"next"`
	Messages []emslink.Message `json:"messages"`
	raw      string
}

func (r *rig) do(cert TestCert, method, path, contentType, body string) answer {
	r.t.Helper()
	req := must[*http.Request](r.t)(http.NewRequestWithContext(r.t.Context(), method, r.srv.URL+"/ems/v1"+path, strings.NewReader(body)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	c := testClient(r.conf(cert.TLS))
	defer c.CloseIdleConnections()
	res := must[*http.Response](r.t)(c.Do(req))
	defer func() { _ = res.Body.Close() }()
	data := must[[]byte](r.t)(io.ReadAll(res.Body))
	a := answer{Status: res.StatusCode, Header: res.Header, raw: string(data)}
	if method != http.MethodHead && strings.HasSuffix(strings.Split(res.Header.Get("Content-Type"), ";")[0], "json") {
		if err := json.Unmarshal(data, &a); err != nil {
			r.t.Fatalf("%s %s: %v in %s", method, path, err, data)
		}
	}
	return a
}

func (r *rig) message(typ emslink.Type) emslink.Message {
	m := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: typ, Reference: r.ref, OccurredAt: time.Now()}
	switch typ {
	case emslink.IncidentAcknowledged:
		m.Acknowledgement = &emslink.Acknowledgement{PartnerIncidentID: "TEST-1"}
	case emslink.HandoverConfirmed:
		m.Confirmation = &emslink.Confirmation{HandoverID: r.handover, FacilityID: "hc_test_1"}
	}
	return m
}

func (r *rig) encoded(typ emslink.Type) string {
	return string(must[[]byte](r.t)(emslink.Encode(r.message(typ))))
}

func TestOnlyAListedCertificateGetsIn(t *testing.T) {
	r := newRig(t)
	dial := func(conf *tls.Config) error {
		c := testClient(conf)
		defer c.CloseIdleConnections()
		res, err := c.Get(r.srv.URL + "/ems/v1/messages")
		if err == nil {
			_ = res.Body.Close()
		}
		return err
	}
	if err := dial(r.conf()); err == nil {
		t.Error("a client without a certificate was let in")
	}
	other := must[*TestCA](t)(NewTestCA())
	if err := dial(r.conf(must[TestCert](t)(other.Issue("desk")).TLS)); err == nil {
		t.Error("a certificate from another authority was let in")
	}
	old := r.conf(r.desk.TLS)
	old.MaxVersion = tls.VersionTLS12
	if err := dial(old); err == nil {
		t.Error("TLS 1.2 was accepted")
	}
	stranger := must[TestCert](t)(r.ca.Issue("stranger"))
	if a := r.do(stranger, "GET", "/messages", "", ""); a.Status != 403 || a.Code != "unknown_partner" || len(a.Messages) != 0 {
		t.Errorf("a signed certificate that is not on the list: %d %s", a.Status, a.raw)
	}
	delete(r.partners, Pin(r.desk.TLS.Leaf))
	r.api.SetPartners(r.partners)
	if a := r.do(r.desk, "GET", "/messages", "", ""); a.Status != 403 {
		t.Errorf("a partner taken off the list still gets %d", a.Status)
	}
	// Behind a mistaken plain listener, the handler itself refuses.
	w := httptest.NewRecorder()
	r.api.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/ems/v1/messages", nil))
	if w.Code != 401 {
		t.Errorf("without TLS: %d", w.Code)
	}
}

func TestEachPartnerReadsOnlyItsOwnMessages(t *testing.T) {
	r := newRig(t)
	desk, clinic := r.do(r.desk, "GET", "/messages", "", ""), r.do(r.clinic, "GET", "/messages", "", "")
	if len(desk.Messages) != r.incidentCount || strings.Contains(desk.raw, "handover") {
		t.Errorf("912 reads %d messages, want %d without a handover", len(desk.Messages), r.incidentCount)
	}
	if len(clinic.Messages) != 1 || clinic.Messages[0].Type != emslink.HandoverRecorded {
		t.Errorf("the facility reads %s", clinic.raw)
	}
	if other := r.do(r.other, "GET", "/messages", "", ""); len(other.Messages) != 0 {
		t.Errorf("another facility reads %s", other.raw)
	}
	if desk.Header.Get("Cache-Control") != "no-store" {
		t.Error("an answer with incident data may be cached")
	}
}

func TestReadingInPagesLosesAndRepeatsNothing(t *testing.T) {
	r := newRig(t)
	var read []string // by whom, up to where
	r.api.Read = func(partner, after, next string) { read = append(read, partner+" "+after+" "+next) }
	var want []string
	var ids []uuid.UUID
	cursor := ""
	for {
		a := r.do(r.desk, "GET", "/messages?limit=3&after="+cursor, "", "")
		if a.Status != 200 {
			t.Fatal(a.raw)
		}
		want = append(want, emslink.EMS912().ID+" "+cursor+" "+a.Next)
		if len(a.Messages) == 0 {
			break
		}
		for _, m := range a.Messages {
			ids = append(ids, m.ID)
		}
		cursor = a.Next
	}
	// A health check with HEAD gets no messages. It still shows what the partner has.
	first := r.do(r.desk, "GET", "/messages?limit=3", "", "")
	for _, after := range []string{"", first.Next} {
		if a := r.do(r.desk, "HEAD", "/messages?after="+after, "", ""); a.Status != 200 || a.raw != "" {
			t.Errorf("HEAD: %d %s", a.Status, a.raw)
		}
	}
	want = append(want, emslink.EMS912().ID+"  "+first.Next, emslink.EMS912().ID+"  ", emslink.EMS912().ID+" "+first.Next+" "+first.Next)
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	if len(ids) != r.incidentCount || len(seen) != r.incidentCount {
		t.Errorf("read %d messages, %d different, want %d", len(ids), len(seen), r.incidentCount)
	}
	for query, code := range map[string]string{"after=nonsense": "invalid_cursor", "limit=0": "invalid_limit", "limit=201": "invalid_limit", "limit=x": "invalid_limit"} {
		if a := r.do(r.desk, "GET", "/messages?"+query, "", ""); a.Status != 400 || a.Code != code {
			t.Errorf("%s: %d %s", query, a.Status, a.raw)
		}
	}
	// What it asked after shows what it has, and no wrong cursor does.
	if len(want) < 2 || !slices.Equal(read, want) {
		t.Errorf("the partner is noted to have read to %q, want %q", read, want)
	}
}

func TestSendingTwiceRecordsOnce(t *testing.T) {
	r := newRig(t)
	body := r.encoded(emslink.IncidentAcknowledged)
	if a := r.do(r.desk, "POST", "/messages", "application/json", body); a.Status != 201 || a.Result != "recorded" {
		t.Fatalf("first: %d %s", a.Status, a.raw)
	}
	// The same message with other white space is still the same message.
	if a := r.do(r.desk, "POST", "/messages", "application/json; charset=utf-8", " "+body+"\n"); a.Status != 200 || a.Result != "duplicate" {
		t.Fatalf("second: %d %s", a.Status, a.raw)
	}
	if a := r.do(r.desk, "POST", "/messages", "application/json", strings.Replace(body, "TEST-1", "TEST-2", 1)); a.Status != 409 || a.Code != "message_id_reused" {
		t.Fatalf("changed: %d %s", a.Status, a.raw)
	}
	if n := len(r.journal.Received()); n != 1 {
		t.Fatalf("%d messages recorded, want 1", n)
	}
}

func TestRefusedMessagesAreNotRecorded(t *testing.T) {
	r := newRig(t)
	good := r.encoded(emslink.IncidentAcknowledged)
	unknown := r.message(emslink.IncidentAcknowledged)
	unknown.Reference = "1234567894"
	for name, c := range map[string]struct {
		cert        TestCert
		contentType string
		body        string
		status      int
		code        string
	}{
		"another partner's type":   {r.desk, "application/json", r.encoded(emslink.HandoverConfirmed), 403, "type_not_allowed"},
		"a facility acting as 912": {r.clinic, "application/json", good, 403, "type_not_allowed"},
		"Sauti's own type":         {r.desk, "application/json", r.do(r.desk, "GET", "/messages?limit=1", "", "").firstMessage(t), 403, "type_not_allowed"},
		"an incident not shared":   {r.desk, "application/json", string(must[[]byte](t)(emslink.Encode(unknown))), 404, "unknown_reference"},
		"another's handover":       {r.other, "application/json", r.encoded(emslink.HandoverConfirmed), 404, "unknown_reference"},
		"a name as a number":       {r.desk, "application/json", strings.Replace(good, "TEST-1", "Sarah-Nakato", 1), 422, "invalid_message"},
		"a year that never comes":  {r.desk, "application/json", regexp.MustCompile(`"occurred_at":"[^"]*"`).ReplaceAllString(good, `"occurred_at":"9999-12-31T23:59:59-01:00"`), 422, "invalid_message"},
		"an extra field":           {r.desk, "application/json", strings.Replace(good, "{", `{"caller_phone":"+256772123456",`, 1), 422, "invalid_message"},
		"not JSON":                 {r.desk, "application/json", "hello", 422, "invalid_message"},
		"another media type":       {r.desk, "text/plain", good, 415, "unsupported_media_type"},
		"too large":                {r.desk, "application/json", good + strings.Repeat(" ", maxBody), 413, "too_large"},
	} {
		a := r.do(c.cert, "POST", "/messages", c.contentType, c.body)
		if a.Status != c.status || a.Code != c.code {
			t.Errorf("%s: %d %s, want %d %s", name, a.Status, a.raw, c.status, c.code)
		}
		if strings.Contains(a.raw, "772123456") {
			t.Errorf("%s: the answer repeats the number", name)
		}
	}
	if n := len(r.journal.Received()); n != 0 {
		t.Fatalf("%d refused messages were recorded", n)
	}
}

func (a answer) firstMessage(t *testing.T) string {
	t.Helper()
	return string(must[[]byte](t)(emslink.Encode(a.Messages[0])))
}

func TestAWrongPathIsAlsoAProblemInJSON(t *testing.T) {
	r := newRig(t)
	for _, c := range [][2]string{{"GET", "/message"}, {"DELETE", "/messages"}} {
		if a := r.do(r.desk, c[0], c[1], "", ""); a.Status != 404 || a.Code != "unknown_path" {
			t.Errorf("%s %s: %d %s", c[0], c[1], a.Status, a.raw)
		}
	}
}

func TestReferenceDataHoldsNoTelephoneNumber(t *testing.T) {
	r := newRig(t)
	a := r.do(r.desk, "GET", "/reference-data", "", "")
	if a.Status != 200 || !strings.Contains(a.raw, r.places.Facilities[0].MFLCode) || !strings.Contains(a.raw, r.places.Wards[0].ID) {
		t.Fatalf("%d %s", a.Status, a.raw)
	}
	for _, f := range r.places.Facilities {
		if f.Phone != "" && strings.Contains(a.raw, strings.TrimPrefix(f.Phone, "+")) {
			t.Errorf("the answer carries the number of %s", f.ID)
		}
	}
}

func TestClientSortsAnswersIntoDoneRefusedAndLater(t *testing.T) {
	r := newRig(t)
	status := 0
	var out atomic.Bool // whether this message was noted to go out
	redirected := false
	mux := http.NewServeMux()
	mux.HandleFunc("/in", func(w http.ResponseWriter, r *http.Request) {
		if !out.Load() {
			t.Errorf("%d: the partner has a message before Sauti noted that it goes out", status)
		}
		if status == 0 { // it reads the message, and its answer is lost
			_, _ = io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
	})
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { redirected = true })
	partner := httptest.NewUnstartedServer(mux)
	cert := must[TestCert](t)(r.ca.Issue("partner"))
	partner.TLS = TLSConfig(cert.TLS, r.ca.Pool())
	partner.StartTLS()
	defer partner.Close()
	c := must[*Client](t)(NewClient(partner.URL+"/in", []string{"127.0.0.1"}, r.conf(r.desk.TLS), Pin(cert.TLS.Leaf)))
	m := r.message(emslink.IncidentAcknowledged)
	c.Out = func(id uuid.UUID) { out.Store(id == m.ID) }
	for code, want := range map[int]string{0: "uncertain", 200: "done", 201: "done", 202: "done", 204: "done", 400: "refused", 404: "refused", 409: "refused", 410: "refused",
		413: "refused", 415: "refused", 422: "refused", 303: "uncertain", 307: "later", 401: "later", 403: "later", 405: "later", 408: "later", 429: "later", 500: "uncertain", 502: "uncertain", 503: "uncertain", 504: "uncertain"} {
		status = code
		out.Store(false)
		err := c.Send(t.Context(), m)
		got := "later"
		if err == nil {
			got = "done"
		} else if errors.Is(err, emslink.ErrRefused) {
			got = "refused"
		} else if errors.Is(err, emslink.ErrUncertain) {
			got = "uncertain"
		}
		if got != want {
			t.Errorf("%d: %s, want %s (%v)", code, got, want, err)
		}
	}
	if redirected {
		t.Error("the client followed a redirect with an incident in its body")
	}
	// With TLS 1.3 the partner turns our certificate down after the connection looks open.
	// If the connection closes before its "no" is read, the client cannot know, and says so.
	status = 200
	clear := 0
	stranger := must[TestCert](t)(must[*TestCA](t)(NewTestCA()).Issue("sauti"))
	for range 20 {
		c := must[*Client](t)(NewClient(partner.URL+"/in", []string{"127.0.0.1"}, r.conf(stranger.TLS), Pin(cert.TLS.Leaf)))
		err := c.Send(t.Context(), m)
		if err == nil || errors.Is(err, emslink.ErrRefused) || errors.Is(err, emslink.ErrUncertain) && !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a certificate that the partner turns down: err = %v, want a temporary failure, and no doubt that it has nothing", err)
		}
		if !errors.Is(err, emslink.ErrUncertain) {
			clear++
		}
	}
	if clear == 0 {
		t.Error("the client never says that a partner which turns its certificate down has nothing")
	}
	partner.Close()
	// On a connection from before, the message can go out before the close shows.
	if err := c.Send(t.Context(), m); err == nil || errors.Is(err, emslink.ErrRefused) {
		t.Errorf("a partner that just went down: err = %v, want a temporary failure", err)
	}
	c = must[*Client](t)(NewClient(partner.URL+"/in", []string{"127.0.0.1"}, r.conf(r.desk.TLS), Pin(cert.TLS.Leaf)))
	c.Out = func(uuid.UUID) { t.Error("a message is noted to go out to a partner that is down") }
	if err := c.Send(t.Context(), m); err == nil || errors.Is(err, emslink.ErrRefused) || errors.Is(err, emslink.ErrUncertain) {
		t.Errorf("a partner that is down: err = %v, want a temporary failure, and no doubt that it has nothing", err)
	}
}

type tripFunc func(*http.Request) (*http.Response, error)

func (f tripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Only what the last connection did counts, and only a certificate that was
// turned down proves that the partner did not read the message.
func TestClientIsCertainOnlyWithProof(t *testing.T) {
	m := newRig(t).message(emslink.IncidentAcknowledged)
	down := errors.New("connection refused")
	alert := func(op, text string) error { return &net.OpError{Op: op, Err: errors.New("tls: " + text)} }
	for name, x := range map[string]struct {
		connections []bool // whether each try got one
		err         error
		uncertain   bool
	}{
		"no connection":                   {[]bool{false}, down, false},
		"no answer":                       {[]bool{true}, io.EOF, true},
		"an old connection, then none":    {[]bool{true, false}, down, false},
		"an old connection, then another": {[]bool{true, true}, io.EOF, true},
		"an unknown authority":            {[]bool{true}, alert("remote error", "unknown certificate authority"), false},
		"no access":                       {[]bool{true}, alert("remote error", "access denied"), false},
		"the partner's TLS failed":        {[]bool{true}, alert("remote error", "internal error"), true},
		"our TLS failed":                  {[]bool{true}, alert("local error", "bad certificate"), true},
	} {
		c := &Client{url: "https://127.0.0.1/in", http: &http.Client{Transport: tripFunc(func(r *http.Request) (*http.Response, error) {
			trace := httptrace.ContextClientTrace(r.Context())
			for _, ok := range x.connections {
				trace.GetConn("127.0.0.1:443")
				if ok {
					trace.GotConn(httptrace.GotConnInfo{})
				}
			}
			return nil, x.err
		})}}
		if err := c.Send(t.Context(), m); !errors.Is(err, x.err) || errors.Is(err, emslink.ErrUncertain) != x.uncertain {
			t.Errorf("%s: err = %v, want uncertain %v", name, err, x.uncertain)
		}
	}
}

func TestClientReachesOnlyAllowedHTTPSHosts(t *testing.T) {
	r := newRig(t)
	for _, address := range []string{"http://127.0.0.1/in", "127.0.0.1/in", "https:///in", "https://user:secret@127.0.0.1/in", "https://127.0.0.1/in?key=secret"} {
		if _, err := NewClient(address, []string{"127.0.0.1"}, r.conf(r.desk.TLS), "pin"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", address, err)
		}
	}
	open, anybody := r.conf(r.desk.TLS), r.conf(r.desk.TLS)
	open.InsecureSkipVerify, anybody.RootCAs = true, nil
	for name, c := range map[string]*tls.Config{"no certificate": r.conf(), "no check of the server": open, "every public authority": anybody, "nothing": nil} {
		if _, err := NewClient("https://127.0.0.1/in", nil, c, "pin"); err == nil {
			t.Errorf("a client with %s was made", name)
		}
	}
	if _, err := NewClient("https://127.0.0.1/in", nil, r.conf(r.desk.TLS), ""); err == nil {
		t.Error("a client without the pin of the server was made")
	}
	// Another certificate of the same authority must not receive an incident.
	wrong := must[*Client](t)(NewClient(r.srv.URL+"/ems/v1/messages", []string{"127.0.0.1"}, r.conf(r.desk.TLS), Pin(r.clinic.TLS.Leaf)))
	if err := wrong.Send(t.Context(), r.message(emslink.IncidentAcknowledged)); err == nil || len(r.journal.Received()) != 0 {
		t.Errorf("a server with another certificate received a message: err = %v", err)
	}
	c := must[*Client](t)(NewClient(r.srv.URL+"/ems/v1/messages", nil, r.conf(r.desk.TLS), Pin(r.server.TLS.Leaf)))
	if err := c.Send(t.Context(), r.message(emslink.IncidentAcknowledged)); !errors.Is(err, egress.ErrDenied) {
		t.Errorf("a host that is not allowed: err = %v, want ErrDenied", err)
	}
	bad := r.message(emslink.IncidentAcknowledged)
	bad.Acknowledgement.PartnerIncidentID = "0772123456"
	ok := must[*Client](t)(NewClient(r.srv.URL+"/ems/v1/messages", []string{"127.0.0.1"}, r.conf(r.desk.TLS), Pin(r.server.TLS.Leaf)))
	if err := ok.Send(t.Context(), bad); !errors.Is(err, emslink.ErrInvalid) || len(r.journal.Received()) != 0 {
		t.Errorf("a phone number left Sauti: err = %v", err)
	}
}

// Taking a partner off the list happens while others are being served.
func TestThePartnerListCanChangeWhileServing(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				r.api.SetPartners(r.partners)
			}
		}
	})
	for range 50 {
		if a := r.do(r.desk, "GET", "/messages?limit=1", "", ""); a.Status != 200 {
			t.Errorf("%d %s", a.Status, a.raw)
		}
	}
	close(stop)
	wg.Wait()
}

func TestAnExpiredCertificateIsRefusedOnAnOpenConnection(t *testing.T) {
	r := newRig(t)
	w, req := httptest.NewRecorder(), httptest.NewRequest("GET", "/ems/v1/messages", nil)
	old := *r.desk.TLS.Leaf
	old.NotAfter = time.Now().Add(-time.Second)
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{&old}, VerifiedChains: [][]*x509.Certificate{{&old}}}
	r.srv.Config.Handler.ServeHTTP(w, req)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "expired") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestAStrangerCannotWriteIntoTheLog(t *testing.T) {
	var out bytes.Buffer
	l := ConnectionLog(slog.New(slog.NewTextHandler(&out, nil)))
	for range 100 {
		l.Print(`http: TLS handshake error: unsupported protocols (["0772123456 Sarah"])`)
	}
	if n := strings.Count(out.String(), "\n"); n != 1 || strings.Contains(out.String(), "Sarah") {
		t.Errorf("%d lines: %s", n, out.String())
	}
}
