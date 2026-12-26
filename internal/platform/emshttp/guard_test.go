package emshttp

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/platform/metrics"
)

func TestEachPartnerHasItsOwnLimit(t *testing.T) {
	now := time.Now()
	g := newGuard(func() time.Time { return now }, []string{"a", "b"})
	call := func(id string) bool {
		_, ok := g.enter(id)
		if ok {
			g.leave(id, true)
		}
		return ok
	}
	for i := range burst {
		if !call("a") {
			t.Fatalf("refused after %d requests, want %d allowed", i, burst)
		}
	}
	if call("a") {
		t.Error("no limit after a burst")
	}
	if !call("b") {
		t.Error("one partner used up the other's limit")
	}
	now = now.Add(time.Second)
	for i := range ratePerSecond {
		if !call("a") {
			t.Fatalf("only %d requests allowed after a second, want %d", i, ratePerSecond)
		}
	}
	if call("a") {
		t.Error("more than the rate was allowed")
	}
	for range maxInFlight {
		if _, ok := g.enter("b"); !ok {
			t.Fatal("refused below the limit of requests at once")
		}
	}
	if _, ok := g.enter("b"); ok {
		t.Error("no limit on requests at once")
	}
}

func TestSilenceFollowsTheQuietestPartner(t *testing.T) {
	now := time.Now()
	g := newGuard(func() time.Time { return now }, []string{"a", "b"})
	now = now.Add(time.Minute)
	_, _ = g.enter("a")
	g.leave("a", true)
	if got := g.silence(); got != time.Minute {
		t.Errorf("silence = %v while b has said nothing for a minute", got)
	}
	_, _ = g.enter("b")
	g.leave("b", false) // a failed answer is no contact
	if got := g.silence(); got != time.Minute {
		t.Errorf("silence = %v after a failed answer to b", got)
	}
}

func TestTheLimitAnswersWithATimeToWait(t *testing.T) {
	r := newRig(t)
	r.api.guard.state["ems-912"].tokens = 0
	a := r.do(r.desk, "GET", "/messages", "", "")
	if a.Status != http.StatusTooManyRequests || a.Code != "rate_limited" || a.Header.Get("Retry-After") != "1" {
		t.Errorf("%d %s, Retry-After %q", a.Status, a.raw, a.Header.Get("Retry-After"))
	}
	if a := r.do(r.clinic, "GET", "/messages", "", ""); a.Status != 200 {
		t.Errorf("the other partner got %d", a.Status)
	}
}

// Somebody must be able to see who did what, and nobody may learn about an incident there.
func TestEachRequestIsCountedAndLoggedWithoutTheIncident(t *testing.T) {
	r := newRig(t)
	var log bytes.Buffer
	reg := metrics.NewRegistry()
	r.api.Log, r.api.Metrics = slog.New(slog.NewJSONHandler(&log, nil)), NewMetrics(reg)
	body := r.encoded(emslink.IncidentAcknowledged)
	for range 2 {
		r.do(r.desk, "POST", "/messages", "application/json", body)
	}
	r.do(r.desk, "POST", "/messages", "application/json", `{"caller":"0772123456"}`)
	r.do(must[TestCert](t)(r.ca.Issue("stranger")), "GET", "/messages", "", "")
	for name, want := range map[string]float64{"sauti_ems_requests_total": 4, "sauti_ems_refused_total": 2,
		"sauti_ems_messages_recorded_total": 1, "sauti_ems_messages_duplicate_total": 1, "sauti_ems_failed_total": 0} {
		if got, ok := reg.Value(name); !ok || got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for _, want := range []string{`"partner":"ems-912"`, `"result":"recorded"`, `"result":"invalid_message"`, `"result":"unknown_partner"`, `"type":"incident.acknowledged"`} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log has no %s:\n%s", want, log.String())
		}
	}
	for _, secret := range []string{string(r.ref), "TEST-1", "0772123456", "obstetric"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

func TestPermissionIsCheckedBeforeTheContent(t *testing.T) {
	r := newRig(t)
	bad := strings.Replace(r.encoded(emslink.HandoverConfirmed), "hc_test_1", "0772123456", 1)
	if a := r.do(r.desk, "POST", "/messages", "application/json", bad); a.Code != "type_not_allowed" {
		t.Errorf("a type that 912 may not send, with bad content: %s", a.raw)
	}
}
