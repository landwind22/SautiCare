package africastalking

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/egress"
)

func smsServer(t *testing.T, status int, body string, seen *url.Values, key *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/version1/messaging" || r.Header.Get("Accept") != "application/json" {
			http.Error(w, "bad request shape", http.StatusBadRequest)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		if seen != nil {
			*seen = r.PostForm
		}
		if key != nil {
			*key = r.Header.Get("apiKey")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func recipients(code int, status, id string) string {
	return fmt.Sprintf(`{"SMSMessageData":{"Message":"Sent to 1/1","Recipients":[{"statusCode":%d,"number":"+256772000123","status":%q,"cost":"UGX 35","messageId":%q}]}}`,
		code, status, id)
}

func newSMS(t *testing.T, base string) *SMSClient {
	t.Helper()
	u, _ := url.Parse(base)
	c, err := NewSMSClient(SMSConfig{BaseURL: base, Username: "sandbox", APIKey: "k-" + t.Name(), SenderID: "SAUTI",
		HTTP: egress.NewClient([]string{u.Hostname()}, 2*time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var to, _ = pii.ParsePhone("0772000123")

// The request is Africa's Talking's documented form (username, to, message,
// from) with the API key in the apiKey header; the message ID comes back.
func TestSMSSendsTheDocumentedRequest(t *testing.T) {
	var form url.Values
	var key string
	srv := smsServer(t, http.StatusCreated, recipients(101, "Success", "ATXid_abc123"), &form, &key)
	id, err := newSMS(t, srv.URL).Send(context.Background(), to, "Sauti alert 123 456 7890")
	if err != nil || id != "ATXid_abc123" {
		t.Fatalf("Send: %q %v", id, err)
	}
	if form.Get("username") != "sandbox" || form.Get("to") != "+256772000123" || form.Get("message") != "Sauti alert 123 456 7890" ||
		form.Get("from") != "SAUTI" || key != "k-"+t.Name() {
		t.Fatalf("request form %v key %q", form, key)
	}
}

// Accepted (100 Processed, 101 Sent, 102 Queued) is a send; a refusal by the
// provider (401–409, 502) is ErrSMSRejected — nothing went out; anything
// else (a 500 or 501 status, a server error, a timeout, an unreadable
// answer) is an unknown outcome that must never be retried blindly.
func TestSMSStatusMapping(t *testing.T) {
	for _, tc := range []struct {
		http     int
		body     string
		rejected bool
		ok       bool
	}{
		{201, recipients(100, "Processed", "a"), false, true},
		{201, recipients(102, "Queued", "b"), false, true},
		{201, recipients(403, "InvalidPhoneNumber", "None"), true, false},
		{201, recipients(406, "UserInBlacklist", "None"), true, false},
		{201, recipients(502, "RejectedByGateway", "None"), true, false},
		{201, recipients(500, "InternalServerError", "None"), false, false},
		{401, `The supplied authentication is invalid`, true, false},
		{500, `oops`, false, false},
		{201, `not json`, false, false},
		{201, `{"SMSMessageData":{"Recipients":[]}}`, false, false},
	} {
		srv := smsServer(t, tc.http, tc.body, nil, nil)
		id, err := newSMS(t, srv.URL).Send(context.Background(), to, "x")
		switch {
		case tc.ok && (err != nil || id == ""):
			t.Errorf("%d %s: %q %v, want sent", tc.http, tc.body, id, err)
		case tc.rejected && !errors.Is(err, ErrSMSRejected):
			t.Errorf("%d %s: %v, want rejected", tc.http, tc.body, err)
		case !tc.ok && !tc.rejected && (err == nil || errors.Is(err, ErrSMSRejected)):
			t.Errorf("%d %s: %v, want an unknown outcome", tc.http, tc.body, err)
		}
	}
}

// A slow provider is cut off by the caller's deadline: unknown, not sent.
func TestSMSTimeoutIsUnknown(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	t.Cleanup(func() { close(block); srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := newSMS(t, srv.URL).Send(ctx, to, "x"); err == nil || errors.Is(err, ErrSMSRejected) {
		t.Fatalf("timeout: %v", err)
	}
}

// answer is one answer of a fake provider, given after it has thought for slow.
type answer struct {
	http       int
	retryAfter string
	body       string
	slow       time.Duration
}

// provider gives its answers in turn, and records when it was asked.
type provider struct {
	answers []answer
	asked   []time.Time
	forms   []string
}

func (p *provider) RoundTrip(r *http.Request) (*http.Response, error) {
	form, _ := io.ReadAll(r.Body)
	p.asked, p.forms = append(p.asked, time.Now()), append(p.forms, string(form))
	a := p.answers[min(len(p.asked), len(p.answers))-1]
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-time.After(a.slow):
	}
	h := http.Header{}
	if a.retryAfter != "" {
		h.Set("Retry-After", a.retryAfter)
	}
	return &http.Response{StatusCode: a.http, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), Request: r}, nil
}

// send sends one SMS to the provider within the 5 s that dispatch allows.
func (p *provider) send(t *testing.T) (string, error) {
	t.Helper()
	c, err := NewSMSClient(SMSConfig{BaseURL: "https://sms.test", Username: "u", APIKey: "k", HTTP: &http.Client{Transport: p}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return c.Send(ctx, to, "Sauti alert")
}

// F-22: a provider that is too busy in a surge gets the same message once more,
// after the time it asks for, at most 2 s.
func TestThrottledSendRetriesOnce(t *testing.T) {
	taken := answer{http: 201, body: recipients(101, "Success", "ATXid_2")}
	for name, tc := range map[string]struct {
		first answer
		wait  time.Duration
	}{
		"429":                {answer{http: 429}, 500 * time.Millisecond},
		"408":                {answer{http: 408}, 500 * time.Millisecond},
		"seconds":            {answer{http: 429, retryAfter: "1"}, time.Second},
		"a date":             {answer{http: 429, retryAfter: "Sat, 01 Jan 2000 00:00:01 GMT"}, time.Second}, // synctest starts at midnight on that day
		"a long wait":        {answer{http: 429, retryAfter: "3600"}, 2 * time.Second},
		"a wait of ages":     {answer{http: 429, retryAfter: "10000000000"}, 2 * time.Second},
		"a negative wait":    {answer{http: 429, retryAfter: "-1"}, 0},
		"less than nothing":  {answer{http: 429, retryAfter: "-10000000000"}, 0}, // as nanoseconds it would wrap round to more than 2 s
		"an unreadable wait": {answer{http: 429, retryAfter: "soon"}, 500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &provider{answers: []answer{tc.first, taken}}
				id, err := p.send(t)
				if err != nil || id != "ATXid_2" || len(p.asked) != 2 {
					t.Fatalf("%q, %v after %d requests; want sent by the second", id, err, len(p.asked))
				}
				if got := p.asked[1].Sub(p.asked[0]); got != tc.wait || p.forms[0] != p.forms[1] {
					t.Fatalf("retried after %v with %q, want the same message after %v", got, p.forms[1], tc.wait)
				}
			})
		})
	}
}

// Throttled twice, or with no time left for a second answer: not sent, but not
// refused for good either, and never a third request.
func TestAThrottledSendIsNotARejection(t *testing.T) {
	for name, tc := range map[string]struct {
		answers  []answer
		requests int
	}{
		"twice":   {[]answer{{http: 429}, {http: 408}}, 2},
		"no time": {[]answer{{http: 429, slow: 3 * time.Second, retryAfter: "2"}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &provider{answers: tc.answers}
				if _, err := p.send(t); !errors.Is(err, ErrSMSThrottled) || errors.Is(err, dispatch.ErrRejected) || len(p.asked) != tc.requests {
					t.Fatalf("%v after %d requests, want throttled after %d", err, len(p.asked), tc.requests)
				}
			})
		})
	}
}

// Whatever may have reached the responder is never sent again.
func TestOnlyAThrottledSendIsRetried(t *testing.T) {
	for name, a := range map[string]answer{
		"server error":       {http: 503, retryAfter: "1"},
		"refused":            {http: 401},
		"no answer in time":  {http: 201, slow: time.Minute},
		"unreadable answer":  {http: 201, body: "?"},
		"recipient refused":  {http: 201, body: recipients(405, "InsufficientBalance", "None")},
		"unknown for one":    {http: 201, body: recipients(500, "InternalServerError", "None")},
		"provider's gateway": {http: 504},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &provider{answers: []answer{a}}
				if _, err := p.send(t); err == nil || len(p.asked) != 1 {
					t.Fatalf("%v after %d requests, want one request and an error", err, len(p.asked))
				}
			})
		})
	}
}

// Neither the number nor the key ever appears in an error (they reach logs).
func TestSMSErrorsCarryNoNumberOrKey(t *testing.T) {
	srv := smsServer(t, 201, recipients(403, "InvalidPhoneNumber", "None"), nil, nil)
	_, err := newSMS(t, srv.URL).Send(context.Background(), to, "x")
	if err == nil || strings.Contains(err.Error(), "772000123") || strings.Contains(err.Error(), "k-") {
		t.Fatalf("error %v", err)
	}
}

func TestNewSMSClientValidates(t *testing.T) {
	for _, c := range []SMSConfig{
		{BaseURL: "https://x", Username: "u", HTTP: http.DefaultClient},            // no key
		{BaseURL: "ftp://x", Username: "u", APIKey: "k", HTTP: http.DefaultClient}, // bad scheme
		{BaseURL: "https://x", APIKey: "k", HTTP: http.DefaultClient},              // no username
		{BaseURL: "https://x", Username: "u", APIKey: "k"},                         // no egress client
		{BaseURL: "https://x", Username: "u", APIKey: "k", SenderID: "TOO-LONG-SENDER-ID", HTTP: http.DefaultClient},
	} {
		if _, err := NewSMSClient(c); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
}
