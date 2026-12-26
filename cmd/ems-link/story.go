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
// again, and its ambulance request and a handover are withdrawn.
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
	due []emslink.Message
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
	end := emslink.SampleEnd
	// Nothing in Sauti leads to the messages below yet, so they are made here.
	if merges {
		end += 3 * time.Minute
		// Another facility expects the patient first, and is then told otherwise.
		other := p.places.Facilities[len(p.places.Facilities)-1].ID
		coming := envelope(emslink.HandoverRecorded, ref, s.At(19*time.Minute))
		coming.Handover = &emslink.Handover{FacilityID: other, Severity: first.Severity, Category: first.Category, AgeBand: first.AgeBand}
		gone := envelope(emslink.HandoverWithdrawn, ref, s.At(22*time.Minute))
		gone.NoHandover = &emslink.NoHandover{FacilityID: other}
		msgs = append(msgs, coming, gone)
	}
	erasure := envelope(emslink.ErasureRequested, ref, s.At(end+10*time.Minute))
	erasure.Erasure = &emslink.Erasure{Reason: "retention_end"}
	p.due = append(append(p.due, msgs...), erasure)
	slices.SortStableFunc(p.due, func(a, b emslink.Message) int { return a.OccurredAt.Compare(b.OccurredAt) })
	p.n++
	p.last.id, p.last.ref, p.last.ends = events[0].IncidentID, ref, s.At(emslink.SampleEnd)
	return p.publish(now)
}

// publish hands over what is due. The caller holds the lock.
func (p *player) publish(now time.Time) error {
	for len(p.due) > 0 && !p.due[0].OccurredAt.After(now) {
		next := p.due[0]
		p.due = p.due[1:]
		if next.Withdrawal != nil && p.journal.Served(next.Withdrawal.RequestID) {
			continue
		}
		if err := p.journal.Publish(next); err != nil {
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
