package main

import (
	"context"
	"errors"
	"log/slog"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/africastalking"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// smsResults counts what became of each message and logs why one was not
// sent. The attempt rows say only sent, failed or unknown, so without these
// an SMS account out of credit looked like a quiet night: dispatch went on and
// nobody was told.
type smsResults struct {
	messenger
	log                    *slog.Logger
	sent, refused, unknown *metrics.Counter
}

func newSMSResults(m messenger, reg *metrics.Registry, log *slog.Logger) smsResults {
	return smsResults{messenger: m, log: log,
		sent:    reg.Counter("sauti_sms_sent_total", "SMS messages the provider took."),
		refused: reg.Counter("sauti_sms_refused_total", "SMS messages the provider refused: nothing was sent."),
		unknown: reg.Counter("sauti_sms_unknown_total", "SMS messages whose result is unknown: the provider did not answer or was too busy, or Sauti could not read what the message needs."),
	}
}

func (s smsResults) count(err error) {
	switch {
	case err == nil:
		s.sent.Add(1)
	case errors.Is(err, africastalking.ErrSMSRejected):
		s.refused.Add(1)
	case errors.Is(err, dispatch.ErrRejected): // no usable number or text: says nothing about the provider
	default:
		s.unknown.Add(1)
	}
}

func (s smsResults) Deliver(ctx context.Context, d dispatch.Delivery) (string, error) {
	ref, err := s.messenger.Deliver(ctx, d)
	if s.count(err); err != nil {
		s.log.Error("alert SMS not sent", "purpose", d.Purpose, "incident", d.IncidentID, "alert", d.AlertID, "err", err)
	}
	return ref, err
}

func (s smsResults) Notify(ctx context.Context, n dispatch.Notice) (string, error) {
	ref, err := s.messenger.Notify(ctx, n)
	if s.count(err); err != nil {
		s.log.Error("caller SMS not sent", "kind", n.Kind, "incident", n.IncidentID, "err", err)
	}
	return ref, err
}

func (s smsResults) NotifyFacility(ctx context.Context, incidentID uuid.UUID, facility string) (string, error) {
	ref, err := s.messenger.NotifyFacility(ctx, incidentID, facility)
	if s.count(err); err != nil {
		s.log.Error("facility SMS not sent", "facility", facility, "incident", incidentID, "err", err)
	}
	return ref, err
}

// Remind's error is logged by the reminder loop.
func (s smsResults) Remind(ctx context.Context, r dispatch.Reminder) (string, error) {
	ref, err := s.messenger.Remind(ctx, r)
	s.count(err)
	return ref, err
}
