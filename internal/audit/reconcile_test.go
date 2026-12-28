package audit

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"
)

// fakeRecords is an operational store whose records are found to be as gaps say.
type fakeRecords struct {
	began, now time.Time
	queue      []OutboxRow // in the order of their IDs
	gaps       map[time.Time]Gap
	misdated   []Gap
	changed    *OutboxRow  // what AuditEntriesKnown finds in place of the row in queue
	asked      []time.Time // the ends of the spans, from began on
	pages      int
	err        error
}

func (r *fakeRecords) AuditSpan(context.Context) (time.Time, time.Time, error) {
	return r.began, r.now, nil
}

func (r *fakeRecords) AuditGaps(_ context.Context, from, to time.Time) ([]Gap, error) {
	if len(r.asked) == 0 {
		r.asked = []time.Time{r.began}
	}
	if last := r.asked[len(r.asked)-1]; !from.Equal(last) || !to.After(from) {
		return nil, fmt.Errorf("asked about %v to %v after %v", from, to, last)
	}
	r.asked = append(r.asked, to)
	var out []Gap
	for at, g := range r.gaps {
		if !at.Before(from) && at.Before(to) {
			out = append(out, g)
		}
	}
	return out, r.err
}

func (r *fakeRecords) AuditMisdated(context.Context) ([]Gap, error) {
	return r.misdated, nil
}

func (r *fakeRecords) AuditEntriesAfter(_ context.Context, after *uuid.UUID) ([]OutboxRow, error) {
	r.pages++
	var page []OutboxRow
	for _, row := range r.queue {
		if (after == nil || bytes.Compare(row.ID[:], after[:]) > 0) && len(page) < 700 {
			page = append(page, row)
		}
	}
	return page, nil
}

func (r *fakeRecords) AuditEntriesKnown(_ context.Context, ids []uuid.UUID) ([]OutboxRow, error) {
	var out []OutboxRow
	for _, row := range r.queue {
		if slices.Contains(ids, row.ID) {
			if r.changed != nil && row.ID == r.changed.ID {
				row = *r.changed
			}
			out = append(out, row)
		}
	}
	return out, nil
}

func (l *fakeLedger) EntriesByID(_ context.Context, ids []uuid.UUID) ([]Entry, error) {
	var out []Entry
	for _, id := range ids {
		if e, ok := l.byID[id]; ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// queued is a row whose entry was made at the same time as its record, or at
// another one.
func queued(t *testing.T, at time.Time, enteredAt ...time.Time) OutboxRow {
	t.Helper()
	id, inc := uuid.NewV7(), uuid.NewV7()
	made := binary.BigEndian.AppendUint64(nil, uint64(append(enteredAt, at)[0].UnixMilli())<<16) //nolint:gosec // G115: a time of today
	copy(id[:6], made)
	p := map[string]any{"entry_id": id.String(), "event_id": uuid.NewV7().String(), "occurred_at": at.UTC().Format("2006-01-02T15:04:05.999999-07:00"),
		"event_type": "screen.answered", "incident_id": inc.String(), "staff_id": nil, "logic_version": nil, "payload_sha256": fmt.Sprintf("%064x", 7)}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return OutboxRow{ID: id, Payload: b}
}

// Every way in which the outbox and the ledger can disagree is named, over more
// entries than one page holds, and every moment since the first record is asked
// about once.
func TestCoverageNamesEveryGap(t *testing.T) {
	now := time.Now().Truncate(time.Microsecond) // as PostgreSQL keeps it
	at := now.Add(-10 * time.Minute)
	r := &fakeRecords{began: now.Add(-50 * time.Hour), now: now, misdated: []Gap{{Problem: GapMisdated, EventType: "c"}}, gaps: map[time.Time]Gap{
		now.Add(-49 * time.Hour):  {Problem: GapNoEntry, EventType: "a"},
		now.Add(-6 * time.Minute): {Problem: GapNoRecord, EventType: "b"},
		now.Add(-4 * time.Minute): {Problem: GapNoEntry, EventType: "too young"},
	}}
	l := newFakeLedger()
	add := func(row OutboxRow) {
		req, err := ParseOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Append(t.Context(), req); err != nil {
			t.Fatal(err)
		}
	}
	for range 1500 {
		row := queued(t, at)
		r.queue = append(r.queue, row)
		add(row)
	}
	want := map[uuid.UUID]string{}
	odd := func(problem string, row OutboxRow, asQueued bool, inLedger *OutboxRow) {
		want[row.ID] = problem
		if asQueued {
			r.queue = append(r.queue, row)
		}
		if inLedger != nil {
			add(*inLedger)
		}
	}
	early := queued(t, r.began.Add(-time.Microsecond)) // no comparison covers it
	odd(GapMisdated, early, true, &early)
	late := queued(t, at.Add(-2*time.Hour), at)
	odd(GapTimes, late, true, &late)
	odd(GapNotInLog, queued(t, at), true, nil)
	odd(GapNotInLog, queued(t, now.Add(-5*time.Minute-time.Second), now.Add(-5*time.Minute+time.Second)), true, nil) // its record was compared
	odd(GapNotInLog, queued(t, now.Add(25*time.Hour)), true, nil)                                                    // its turn would never come
	ahead := queued(t, now.Add(25*time.Hour))
	odd(GapTimes, ahead, true, &ahead)
	edge := queued(t, at.Truncate(time.Millisecond).Add(455*time.Microsecond), at.Add(-time.Hour)) // an ID has no microseconds
	r.queue = append(r.queue, edge)
	add(edge)
	beyond := queued(t, at.Truncate(time.Millisecond), at.Add(-time.Hour-time.Millisecond))
	odd(GapTimes, beyond, true, &beyond)
	mixed := queued(t, now.Add(48*time.Hour), now) // an ID of now does not make it young
	odd(GapTimes, mixed, true, &mixed)
	odd(GapTimes, queued(t, now.Add(2*time.Hour), now), true, nil)
	odd(GapTimes, queued(t, now.Add(24*time.Hour+time.Minute), now.Add(24*time.Hour-time.Minute)), true, nil)
	odd(GapUnread, OutboxRow{ID: queued(t, at).ID, Payload: []byte(`{}`)}, true, nil)
	held := queued(t, at)
	odd(GapUnread, OutboxRow{ID: held.ID, Payload: []byte(`{}`)}, true, &held)
	changed := queued(t, at) // after the first of the two looks at it
	odd(GapUnread, changed, true, &changed)
	r.changed = &OutboxRow{ID: changed.ID, Payload: []byte(`{}`)}
	gone := queued(t, at)
	odd(GapNotQueued, gone, false, &gone)
	odd(GapUnread, OutboxRow{ID: queued(t, now).ID, Payload: []byte(`{}`)}, true, nil) // time does not mend it
	odd(GapUnread, OutboxRow{Payload: []byte(`{}`)}, true, nil)                        // the smallest ID there is
	r.queue = append(r.queue, queued(t, now), queued(t, now.Add(23*time.Hour)))        // the relay may still be on its way
	for field, value := range map[string]any{"event_type": "other", "incident_id": nil, "staff_id": uuid.NewV7().String(),
		"logic_version": "x+sha256:000000000000", "payload_sha256": fmt.Sprintf("%064x", 8), "occurred_at": at.Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.999999-07:00")} {
		row := queued(t, at)
		if field == "event_type" {
			row = queued(t, now) // also if somebody makes it look young
		}
		var p map[string]any
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			t.Fatal(err)
		}
		p[field] = value
		b, _ := json.Marshal(p)
		odd(GapLedger, row, true, &OutboxRow{ID: row.ID, Payload: b})
	}

	slices.SortFunc(r.queue, func(a, b OutboxRow) int { return bytes.Compare(a.ID[:], b.ID[:]) })

	before := now.Add(-5 * time.Minute)
	var found []Gap
	c, err := VerifyCoverage(t.Context(), r, l, before, func(g Gap) { found = append(found, g) })
	if err != nil {
		t.Fatal(err)
	}
	if first, last := r.asked[0], r.asked[len(r.asked)-1]; !first.Equal(r.began) || !last.Equal(before) {
		t.Errorf("asked about %v to %v; want from the first record to 5 minutes ago", first, last)
	}
	if c.Queued != 1521 || c.Entries != 1515 || r.pages < 3 {
		t.Errorf("%d queued on %d pages, %d entries; want 1521 and 1515", c.Queued, r.pages, c.Entries)
	}
	var records []string
	for _, g := range found {
		if g.ID == (uuid.UUID{}) && g.EventType != "" {
			records = append(records, g.Problem+" "+g.EventType)
		} else if want[g.ID] != g.Problem {
			t.Errorf("%s, want %q", g, want[g.ID])
		} else {
			delete(want, g.ID)
		}
	}
	if len(want) > 0 || c.Gaps != int64(len(found)) {
		t.Errorf("not found: %v; %d gaps, %d named", want, c.Gaps, len(found))
	}
	if !slices.Equal(records, []string{GapNoEntry + " a", GapNoRecord + " b", GapMisdated + " c"}) {
		t.Errorf("records: %v", records)
	}
}

// A hand in the store can write anything as the type of a record.
func TestAGapShowsOnlySautisOwnTypes(t *testing.T) {
	const other = " type=(not one of Sauti's)"
	for eventType, want := range map[string]string{"incident.escalated": " type=incident.escalated", "": "", "Jane Doe": other, "jane.doe": other,
		"incident.escalated\ncoverage OK": other, "0772123456": other} {
		g := Gap{Problem: "p", EventType: eventType}
		if got := g.String(); got != "p: "+g.ID.String()+want {
			t.Errorf("%q: %q", eventType, got)
		}
	}
}

// A store that cannot be read is no proof of anything.
func TestCoverageFailsWhenAStoreCannotBeRead(t *testing.T) {
	now := time.Now().Truncate(time.Microsecond) // as PostgreSQL keeps it
	down := errors.New("store down")
	if _, err := VerifyCoverage(t.Context(), &fakeRecords{began: now.Add(-time.Hour), now: now, err: down}, newFakeLedger(), now, func(Gap) {}); !errors.Is(err, down) {
		t.Errorf("err = %v, want %v", err, down)
	}
}

// A reviewer looks up what an entry of the ledger means in the event catalogue.
func TestTheCatalogueHasEveryTypeOfTheLedger(t *testing.T) {
	page, err := os.ReadFile("../../docs/reference/events.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range eventTypes {
		if !strings.Contains(string(page), "`"+name+"`") {
			t.Errorf("docs/reference/events.md does not say what `%s` means", name)
		}
	}
}
