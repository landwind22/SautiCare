package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/africastalking"
	"sautihealth.com/sauti/internal/platform/metrics"
)

type answers struct{ err error }

func (a answers) Deliver(context.Context, dispatch.Delivery) (string, error) { return "ref", a.err }
func (a answers) Notify(context.Context, dispatch.Notice) (string, error)    { return "ref", a.err }
func (a answers) NotifyFacility(context.Context, uuid.UUID, string) (string, error) {
	return "ref", a.err
}
func (a answers) Remind(context.Context, dispatch.Reminder) (string, error) { return "ref", a.err }

// ADR-0068: every message is counted by what became of it, and the provider's
// reason reaches the log. A number that Sauti cannot use is not the
// provider's fault, so it is logged but moves no counter.
func TestEveryMessageIsCountedByItsResult(t *testing.T) {
	refused := fmt.Errorf("%w: status 405 InsufficientBalance", africastalking.ErrSMSRejected)
	for name, c := range map[string]struct {
		err                    error
		sent, refused, unknown float64
		logged                 string
	}{
		"taken":            {nil, 4, 0, 0, ""},
		"refused":          {refused, 0, 4, 0, "InsufficientBalance"},
		"no answer":        {errors.New("africastalking: SMS outcome unknown: HTTP 503"), 0, 0, 4, "HTTP 503"},
		"throttled twice":  {fmt.Errorf("%w: HTTP 429", africastalking.ErrSMSThrottled), 0, 0, 4, "HTTP 429"},
		"no usable number": {fmt.Errorf("%w: the caller left no number", dispatch.ErrRejected), 0, 0, 0, "left no number"},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			reg := metrics.NewRegistry()
			m := newSMSResults(answers{c.err}, reg, slog.New(slog.NewTextHandler(&logs, nil)))
			for method, send := range map[string]func() (string, error){
				"Deliver":        func() (string, error) { return m.Deliver(t.Context(), dispatch.Delivery{}) },
				"Notify":         func() (string, error) { return m.Notify(t.Context(), dispatch.Notice{}) },
				"NotifyFacility": func() (string, error) { return m.NotifyFacility(t.Context(), uuid.NewV7(), "hc") },
				"Remind":         func() (string, error) { return m.Remind(t.Context(), dispatch.Reminder{}) },
			} {
				if ref, err := send(); !errors.Is(err, c.err) || ref != "ref" {
					t.Fatalf("%s: the result changed on its way: %q %v", method, ref, err)
				}
			}
			for metric, want := range map[string]float64{"sauti_sms_sent_total": c.sent, "sauti_sms_refused_total": c.refused, "sauti_sms_unknown_total": c.unknown} {
				if got, ok := reg.Value(metric); !ok || got != want {
					t.Errorf("%s = %v, want %v", metric, got, want)
				}
			}
			want := 3 // the reminder loop logs the fourth
			if c.logged == "" {
				want = 0
			}
			lines, reasons := strings.Count(logs.String(), "level=ERROR"), strings.Count(logs.String(), cmp.Or(c.logged, "level="))
			if lines != want || reasons != want {
				t.Errorf("%d errors and %d reasons logged, want %d:\n%s", lines, reasons, want, logs.String())
			}
		})
	}
}
