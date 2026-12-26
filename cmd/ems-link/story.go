package main

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
)

func envelope(t emslink.Type, ref incident.Reference, at time.Time) emslink.Message {
	return emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: t, Reference: ref, OccurredAt: at}
}

// maxStories keeps the memory of a sandbox that nobody stops small.
const maxStories = 200

// player publishes synthetic emergencies as they happen. Every second one is a
// second call about the one before it: it merges into that and is split off
// again, and its ambulance request and its handover are withdrawn.
type player struct {
	places  location.File
	journal *emslink.Journal
	pace    float64

	mu   sync.Mutex
	n    int
	last struct {
		id   uuid.UUID
		ref  incident.Reference
		ends time.Time
	}
	due []scheduled
}

// scheduled is a message that is published when its time has come, unless
// something has happened by then.
type scheduled struct {
	m      emslink.Message
	unless func() bool
}

// begin adds an emergency. Its first message is due now.
func (p *player) begin(now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := emslink.Sample{Places: p.places, Severity: incident.SevRed, Category: []string{"obstetric", "trauma", "acute_medical", "poisoning"}[p.n/2%4],
		Landmark: p.n / 2 * 7, Pace: p.pace}
	s.Start = now.Add(-time.Duration(float64(emslink.SampleT2) / p.pace)) // 912 hears of it now
	merges := p.n%2 == 1 && now.Before(p.last.ends)
	into := p.last
	if merges {
		s.MergeInto = into.id
	}
	events, err := s.Events()
	if err != nil {
		return err
	}
	msgs, err := emslink.Builder{Share: []incident.Severity{incident.SevRed}, Places: func(string) (location.File, bool) { return p.places, true },
		Reference: func(id uuid.UUID) (incident.Reference, bool) { return into.ref, id == into.id }}.Messages(events)
	if err != nil {
		return err
	}
	ref, first := msgs[0].Reference, msgs[0].Incident
	facility := p.places.Facilities[0].ID
	// Nothing in Sauti leads to the messages below yet, so they are made here.
	ask := envelope(emslink.AmbulanceRequested, ref, s.At(10*time.Minute))
	ask.AmbulanceRequest = &emslink.AmbulanceRequest{RequestID: uuid.NewV7(), ReasonCode: emslink.PendingReasons[p.n%2], Location: first.Location}
	end := emslink.SampleEnd
	if merges {
		end += 3 * time.Minute
	}
	back := envelope(emslink.AmbulanceWithdrawn, ref, s.At(end))
	back.Withdrawal = &emslink.Withdrawal{RequestID: ask.AmbulanceRequest.RequestID}
	handover := envelope(emslink.HandoverRecorded, ref, s.At(19*time.Minute))
	handover.Handover = &emslink.Handover{FacilityID: facility, Severity: first.Severity, Category: first.Category, AgeBand: first.AgeBand}
	erasure := envelope(emslink.ErasureRequested, ref, s.At(end+10*time.Minute))
	erasure.Erasure = &emslink.Erasure{Reason: "retention_end"}

	served := func() bool { return p.served(ask.AmbulanceRequest.RequestID) }
	if merges {
		back.OccurredAt, served = s.At(14*time.Minute), nil // the responder no longer needs it
	}
	msgs = append(msgs, ask, handover, erasure)
	if merges {
		gone := envelope(emslink.HandoverWithdrawn, ref, s.At(22*time.Minute)) // the patient goes elsewhere
		gone.NoHandover = &emslink.NoHandover{FacilityID: facility}
		msgs = append(msgs, gone)
	}
	for _, m := range msgs {
		p.due = append(p.due, scheduled{m: m})
	}
	p.due = append(p.due, scheduled{m: back, unless: served})
	slices.SortStableFunc(p.due, func(a, b scheduled) int { return a.m.OccurredAt.Compare(b.m.OccurredAt) })
	p.n++
	p.last.id, p.last.ref, p.last.ends = events[0].IncidentID, ref, s.At(emslink.SampleEnd)
	return p.publish(now)
}

// served reports whether a unit has taken the patient to a facility. Until
// then the end of the emergency takes the request back, whatever 912 answered.
func (p *player) served(request uuid.UUID) bool {
	return slices.ContainsFunc(p.journal.Received(), func(m emslink.Message) bool {
		return m.Ambulance != nil && m.Ambulance.RequestID != nil && *m.Ambulance.RequestID == request && m.Ambulance.Status == "at_facility"
	})
}

// publish hands over what is due. The caller holds the lock.
func (p *player) publish(now time.Time) error {
	for len(p.due) > 0 && !p.due[0].m.OccurredAt.After(now) {
		next := p.due[0]
		p.due = p.due[1:]
		if next.unless != nil && next.unless() {
			continue
		}
		if err := p.journal.Publish(next.m); err != nil {
			return err
		}
	}
	return nil
}

// run publishes until ctx ends, and begins a new emergency at each interval.
func (p *player) run(ctx context.Context, every time.Duration, log *slog.Logger) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	next := time.Now().Add(every)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			p.mu.Lock()
			err := p.publish(now)
			more := every > 0 && now.After(next) && p.n < maxStories
			p.mu.Unlock()
			if more {
				next = now.Add(every)
				err = p.begin(now)
			}
			if err != nil {
				log.Error("the sandbox could not publish", "err", err)
			}
		}
	}
}

// full reports whether the player takes no more emergencies.
func (p *player) full() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n >= maxStories
}
