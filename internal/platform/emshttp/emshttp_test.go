package emshttp

import (
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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
	events := must[[]incident.Event](t)(emslink.SampleEvents(places, incident.SevRed, time.Now().Add(-time.Hour)))
	ms := must[[]emslink.Message](t)(emslink.Builder{Share: []incident.Severity{incident.SevRed}, Places: places}.Messages(events))
	r := &rig{t: t, ca: must[*TestCA](t)(NewTestCA()), journal: &emslink.Journal{}, ref: ms[0].Reference, incidentCount: len(ms)}
	handover := emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: emslink.HandoverRecorded, Reference: r.ref, OccurredAt: time.Now(),
		Handover: &emslink.Handover{FacilityID: places.Facilities[0].ID, Severity: incident.SevRed, Category: "obstetric", AgeBand: "age_18_59"}}
	if err := r.journal.Publish(append(ms, handover)...); err != nil {
		t.Fatal(err)
	}
	r.desk, r.clinic = must[TestCert](t)(r.ca.Issue("desk")), must[TestCert](t)(r.ca.Issue("clinic"))
	r.other = must[TestCert](t)(r.ca.Issue("other"))
	r.api = &Server{Feed: r.journal, Inbox: r.journal, Places: places, Log: slog.New(slog.DiscardHandler),
		Partners: map[string]emslink.Partner{Pin(r.desk.TLS.Leaf): emslink.EMS912(), Pin(r.clinic.TLS.Leaf): emslink.Facility("clinic", places.Facilities[0].ID), Pin(r.other.TLS.Leaf): emslink.Facility("other", places.Facilities[1].ID)}}
	r.srv = httptest.NewUnstartedServer(r.api.Handler())
	r.srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	r.srv.TLS = TLSConfig(must[TestCert](t)(r.ca.Issue("sauti")).TLS, r.ca.Pool())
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
	if strings.HasSuffix(strings.Split(res.Header.Get("Content-Type"), ";")[0], "json") {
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
		m.Confirmation = &emslink.Confirmation{FacilityID: "hc_test_1"}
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
	delete(r.api.Partners, Pin(r.desk.TLS.Leaf))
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
	var ids []uuid.UUID
	cursor := ""
	for {
		a := r.do(r.desk, "GET", "/messages?limit=3&after="+cursor, "", "")
		if a.Status != 200 {
			t.Fatal(a.raw)
		}
		if len(a.Messages) == 0 {
			break
		}
		for _, m := range a.Messages {
			ids = append(ids, m.ID)
		}
		cursor = a.Next
	}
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

func TestReferenceDataHoldsNoTelephoneNumber(t *testing.T) {
	r := newRig(t)
	a := r.do(r.desk, "GET", "/reference-data", "", "")
	if a.Status != 200 || !strings.Contains(a.raw, r.api.Places.Facilities[0].MFLCode) || !strings.Contains(a.raw, r.api.Places.Wards[0].ID) {
		t.Fatalf("%d %s", a.Status, a.raw)
	}
	for _, f := range r.api.Places.Facilities {
		if f.Phone != "" && strings.Contains(a.raw, strings.TrimPrefix(f.Phone, "+")) {
			t.Errorf("the answer carries the number of %s", f.ID)
		}
	}
}

func TestClientSortsAnswersIntoDoneRefusedAndLater(t *testing.T) {
	r := newRig(t)
	status := 0
	redirected := false
	mux := http.NewServeMux()
	mux.HandleFunc("/in", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(status)
	})
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { redirected = true })
	partner := httptest.NewUnstartedServer(mux)
	partner.TLS = TLSConfig(must[TestCert](t)(r.ca.Issue("partner")).TLS, r.ca.Pool())
	partner.StartTLS()
	defer partner.Close()
	c := must[*Client](t)(NewClient(partner.URL+"/in", []string{"127.0.0.1"}, r.conf(r.desk.TLS)))
	m := r.message(emslink.IncidentAcknowledged)
	for code, want := range map[int]string{200: "done", 201: "done", 400: "refused", 409: "refused", 413: "refused", 422: "refused",
		202: "later", 204: "later", 307: "later", 401: "later", 403: "later", 404: "later", 408: "later", 429: "later", 500: "later", 503: "later"} {
		status = code
		err := c.Send(t.Context(), m)
		got := "later"
		if err == nil {
			got = "done"
		} else if errors.Is(err, emslink.ErrRefused) {
			got = "refused"
		}
		if got != want {
			t.Errorf("%d: %s, want %s (%v)", code, got, want, err)
		}
	}
	if redirected {
		t.Error("the client followed a redirect with an incident in its body")
	}
	partner.Close()
	if err := c.Send(t.Context(), m); err == nil || errors.Is(err, emslink.ErrRefused) {
		t.Errorf("a partner that is down: err = %v, want a temporary failure", err)
	}
}

func TestClientReachesOnlyAllowedHTTPSHosts(t *testing.T) {
	r := newRig(t)
	for _, address := range []string{"http://127.0.0.1/in", "127.0.0.1/in", "https:///in", "https://user:secret@127.0.0.1/in"} {
		if _, err := NewClient(address, []string{"127.0.0.1"}, r.conf(r.desk.TLS)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: err = %v", address, err)
		}
	}
	if _, err := NewClient("https://127.0.0.1/in", nil, r.conf()); err == nil {
		t.Error("a client without a certificate was made")
	}
	c := must[*Client](t)(NewClient(r.srv.URL+"/ems/v1/messages", nil, r.conf(r.desk.TLS)))
	if err := c.Send(t.Context(), r.message(emslink.IncidentAcknowledged)); !errors.Is(err, egress.ErrDenied) {
		t.Errorf("a host that is not allowed: err = %v, want ErrDenied", err)
	}
	bad := r.message(emslink.IncidentAcknowledged)
	bad.Acknowledgement.PartnerIncidentID = "0772123456"
	ok := must[*Client](t)(NewClient(r.srv.URL+"/ems/v1/messages", []string{"127.0.0.1"}, r.conf(r.desk.TLS)))
	if err := ok.Send(t.Context(), bad); !errors.Is(err, emslink.ErrInvalid) || len(r.journal.Received()) != 0 {
		t.Errorf("a phone number left Sauti: err = %v", err)
	}
}
