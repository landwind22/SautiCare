package emslink

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/incident"
)

// Journal is a Feed and an Inbox in memory, for the sandbox and tests. Keeping
// what 912 sends needs a new kind of record, which the DPO must approve first.
type Journal struct {
	// Now is the clock. The default is time.Now.
	Now func() time.Time
	// ReadAt is when the records behind this feed were last read. The default is
	// now, for a journal that is itself the record.
	ReadAt func() time.Time
	// Withheld counts the incidents that this feed could not give in full. The
	// default is none.
	Withheld func() int
	// Since is when this journal began to note what 912 was given. 912 may have
	// had an older request before. The default is that nothing is older.
	Since time.Time

	mu       sync.RWMutex
	seal     cipher.Block // makes the cursors
	out      []Message    // an erased message leaves its place empty
	outAt    []time.Time  // when each came into out
	known    map[uuid.UUID][sha256.Size]byte
	about    map[incident.Reference][]int // the places in out
	erased   map[incident.Reference]bool
	received map[receivedKey][sha256.Size]byte
	order    []Message
	readTo   int                // 912 has all that is before this place in out
	givenTo  int                // 912 was given all that is before this place
	pushed   map[uuid.UUID]push // the messages that went to 912's own address
}

// receivedKey keeps the message IDs of two partners apart.
type receivedKey struct {
	partner string
	id      uuid.UUID
}

func (j *Journal) now() time.Time {
	if j.Now != nil {
		return j.Now().UTC()
	}
	return time.Now().UTC()
}

func (j *Journal) readAt() time.Time {
	if j.ReadAt != nil {
		return j.ReadAt().UTC()
	}
	return j.now()
}

// Served reports whether a unit has taken the patient of a request to a
// facility. Then there is nothing left to take back.
func (j *Journal) Served(request uuid.UUID) bool {
	return slices.ContainsFunc(j.Received(), func(m Message) bool {
		return m.Ambulance != nil && m.Ambulance.RequestID != nil && *m.Ambulance.RequestID == request && m.Ambulance.Status == "at_facility"
	})
}

// ready prepares an empty journal. The caller holds the lock for writing.
func (j *Journal) ready() {
	if j.seal != nil {
		return
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails: it ends the program instead
	j.seal, _ = aes.NewCipher(key)
	j.known, j.about = map[uuid.UUID][sha256.Size]byte{}, map[incident.Reference][]int{}
	j.erased, j.received = map[incident.Reference]bool{}, map[receivedKey][sha256.Size]byte{}
	j.pushed = map[uuid.UUID]push{}
}

// Publish adds messages to the feed. The same message again changes nothing.
// An erasure removes what the journal holds about the incident, and nothing
// about it is taken in afterwards.
func (j *Journal) Publish(ms ...Message) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ready()
	for _, m := range ms {
		m = m.inUTC()
		data, err := Encode(m)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if prev, ok := j.known[m.ID]; ok {
			if prev != sum {
				return ErrConflict
			}
			continue
		}
		if j.erased[m.Reference] {
			continue
		}
		if m.Type == ErasureRequested {
			j.forget(m.Reference)
		}
		j.known[m.ID] = sum
		j.about[m.Reference] = append(j.about[m.Reference], len(j.out))
		j.out, j.outAt = append(j.out, m), append(j.outAt, j.now())
	}
	return nil
}

// forget keeps of each message only what tells who has to hear of the erasure:
// its type and, for a handover, the facility.
func (j *Journal) forget(ref incident.Reference) {
	j.erased[ref] = true
	for _, i := range j.about[ref] {
		m := j.out[i]
		if m.Handover != nil {
			m.Handover = &Handover{FacilityID: m.Handover.FacilityID}
		}
		j.out[i] = Message{Type: m.Type, Reference: ref, Handover: m.Handover, NoHandover: m.NoHandover}
	}
	j.order = slices.DeleteFunc(j.order, func(m Message) bool { return m.Reference == ref })
}

// cursor hides a position, which would tell a partner how many emergencies
// there were. Only this journal can read it back.
func (j *Journal) cursor(pos int) string {
	b := make([]byte, aes.BlockSize)
	binary.BigEndian.PutUint64(b, uint64(pos)) //nolint:gosec // G115: a place in a slice is never negative
	j.seal.Encrypt(b, b)
	return hex.EncodeToString(b)
}

func (j *Journal) position(cursor string) (int, error) {
	b, err := hex.DecodeString(cursor)
	if err != nil || len(b) != aes.BlockSize {
		return 0, ErrCursor
	}
	j.seal.Decrypt(b, b)
	pos := binary.BigEndian.Uint64(b)
	if pos > uint64(len(j.out)) { // any other key gives a huge number
		return 0, ErrCursor
	}
	return int(pos), nil //nolint:gosec // G115: at most len(j.out)
}

// After implements Feed.
func (j *Journal) After(_ context.Context, scope Scope, cursor string, limit int) (Page, error) {
	j.mu.Lock()
	j.ready()
	j.mu.Unlock()
	j.mu.RLock()
	defer j.mu.RUnlock()
	pos := 0
	if cursor != "" {
		var err error
		if pos, err = j.position(cursor); err != nil {
			return Page{}, err
		}
	}
	page := Page{Messages: []Message{}, AsOf: j.readAt()}
	if j.Withheld != nil && slices.Contains(scope.Types, IncidentUpdated) { // it is no matter of a facility
		page.Withheld = j.Withheld()
	}
	for ; pos < len(j.out) && len(page.Messages) < limit; pos++ {
		if j.visible(scope, j.out[pos]) {
			page.Messages = append(page.Messages, j.out[pos])
		}
	}
	page.Next = j.cursor(pos)
	return page, nil
}

// visible adds to Scope.sees that an erased incident leaves only its erasure
// behind, and that a partner hears of that only if it was sent something else
// about the incident.
func (j *Journal) visible(scope Scope, m Message) bool {
	if m.Type != ErasureRequested {
		return scope.sees(m) && !j.erased[m.Reference]
	}
	return scope.sees(m) && slices.ContainsFunc(j.about[m.Reference], func(i int) bool {
		return j.out[i].Type != ErasureRequested && scope.sees(j.out[i])
	})
}

// Record implements Inbox.
func (j *Journal) Record(_ context.Context, partner string, scope Scope, m Message) (Receipt, error) {
	if err := m.CheckClock(j.now()); err != nil {
		return Receipt{}, err
	}
	data, err := Encode(m)
	if err != nil {
		return Receipt{}, err
	}
	sum, key := sha256.Sum256(data), receivedKey{partner, m.ID}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ready()
	r, err := j.answer(scope, m)
	if errors.Is(err, ErrUnknownReference) {
		return Receipt{}, err
	}
	// What was recorded once stays recorded, also if Sauti has changed its mind
	// before the partner asks again.
	if prev, dup := j.received[key]; dup {
		if prev != sum {
			return Receipt{}, ErrConflict
		}
		r.Duplicate = true
		return r, nil
	}
	if err != nil {
		return Receipt{}, err
	}
	j.received[key] = sum
	j.order = append(j.order, m.inUTC())
	return r, nil
}

// answer finds what m is about among the things that were shared in this scope:
// the request that a status names, the facility's own handover for a
// confirmation, and otherwise the incident.
func (j *Journal) answer(scope Scope, m Message) (Receipt, error) {
	var found, back bool
	for _, i := range j.about[m.Reference] {
		o := j.out[i]
		if !scope.sees(o) {
			continue
		}
		switch {
		case m.Confirmation != nil:
			// A withdrawal takes back the records before it, not one that follows.
			if o.Handover != nil && o.ID == m.Confirmation.HandoverID && o.Handover.FacilityID == m.Confirmation.FacilityID {
				found, back = true, false
			} else if o.NoHandover != nil && o.NoHandover.FacilityID == m.Confirmation.FacilityID {
				back = true
			}
		case m.Ambulance != nil && m.Ambulance.RequestID != nil:
			found = found || (o.AmbulanceRequest != nil && o.AmbulanceRequest.RequestID == *m.Ambulance.RequestID)
			back = back || (o.Withdrawal != nil && o.Withdrawal.RequestID == *m.Ambulance.RequestID)
		default:
			found = true
		}
	}
	switch {
	case !found || j.erased[m.Reference]:
		return Receipt{}, ErrUnknownReference
	case m.Confirmation != nil && back:
		return Receipt{}, ErrHandoverWithdrawn
	case m.Ambulance == nil || m.Ambulance.RequestID == nil:
		return Receipt{}, nil
	case back:
		return Receipt{Request: RequestWithdrawn}, nil
	}
	return Receipt{Request: RequestOpen}, nil
}

// ReadBy912 notes that 912 asked for what follows after, and was given all up to
// next. It got after with the messages before it, so it has those. The page that
// it is given now may still be lost.
func (j *Journal) ReadBy912(after, next string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ready()
	if pos, err := j.position(after); err == nil {
		j.readTo = max(j.readTo, pos)
	}
	if pos, err := j.position(next); err == nil {
		j.givenTo = max(j.givenTo, pos)
	}
}

// push is what is known about a message that went to 912's own address.
type push int

const (
	pushing push = iota + 1 // the first try is under way
	maybe                   // a try ended, and 912 may have the message or not
	taken
)

// PushingTo912 notes that a message is about to go to 912's own address. From
// now on 912 may have it.
func (j *Journal) PushingTo912(id uuid.UUID) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ready()
	j.pushed[id] = max(j.pushed[id], pushing)
}

// PushedTo912 notes how it went. A later failure or refusal says nothing about
// the copy that went out before it.
func (j *Journal) PushedTo912(id uuid.UUID, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ready()
	switch {
	case err == nil:
		j.pushed[id] = taken
	case errors.Is(err, ErrUncertain):
		j.pushed[id] = max(j.pushed[id], maybe)
	case j.pushed[id] == pushing:
		delete(j.pushed, id)
	}
}

// Received lists what partners sent, in the order of arrival.
func (j *Journal) Received() []Message {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return slices.Clone(j.order)
}

// Thread is one incident as the 912 centre has it: the request that stands, and
// what 912 has said that still counts.
type Thread struct {
	Reference   incident.Reference `json:"reference"`
	RequestID   *uuid.UUID         `json:"request_id,omitzero"`
	RequestedAt *time.Time         `json:"requested_at,omitzero"`
	// PublishedAt is when the request came into the feed, which can be long after
	// RequestedAt.
	PublishedAt *time.Time `json:"published_at,omitzero"`
	// Received reports whether 912 has shown that it has the request. NotGiven
	// reports whether it cannot have it: Sauti never handed the request out.
	// Without either, nobody can tell.
	Received bool `json:"received,omitzero"`
	NotGiven bool `json:"not_given,omitzero"`
	// Answered reports whether 912 has said anything about RequestID. Answers may
	// not show it: a unit can have newer news about something else.
	Answered bool      `json:"answered,omitzero"`
	Answers  []Message `json:"answers"`
	// MoreUnits counts the reports on units that Answers leaves out, beyond maxUnits.
	MoreUnits int `json:"more_units,omitzero"`
}

// The console reads all incidents in one reply, so the reply has a limit. A
// fault at 912 on one incident must not crowd out the others, hence maxUnits.
// The board of the console lists the 200 oldest, well within maxThreads.
const (
	maxUnits   = 20
	maxThreads = 500
)

// stands reports whether a message names the request that stands.
func (t *Thread) stands(m Message) bool {
	return t.RequestID != nil && m.Ambulance != nil && m.Ambulance.RequestID != nil && *m.Ambulance.RequestID == *t.RequestID
}

// counts reports whether an answer is about the incident as it stands: 912 has
// seen it, it decides on the request that it has now, or it tells of a unit.
func (t *Thread) counts(m Message) bool {
	return m.Acknowledgement != nil || (m.Ambulance != nil && m.Ambulance.Unit != "") || t.stands(m)
}

// trim keeps maxUnits reports on units: first those on the request that stands,
// then the newest.
func (t *Thread) trim() {
	var units []int // places in Answers
	for i, m := range t.Answers {
		if m.Ambulance != nil && m.Ambulance.Unit != "" {
			units = append(units, i)
		}
	}
	if len(units) <= maxUnits {
		return
	}
	slices.SortStableFunc(units, func(a, b int) int {
		x, y := t.Answers[a], t.Answers[b]
		if first := t.stands(x); first != t.stands(y) {
			if first {
				return -1
			}
			return 1
		}
		return y.OccurredAt.Compare(x.OccurredAt)
	})
	t.MoreUnits = len(units) - maxUnits
	rest := units[maxUnits:]
	slices.Sort(rest)
	for _, i := range slices.Backward(rest) {
		t.Answers = slices.Delete(t.Answers, i, i+1)
	}
}

// Threads lists the incidents that were shared and are neither over nor erased,
// the first one first. Of several answers about the same thing only the newest
// is there, by 912's own time, as the contract says. News of a unit about an
// earlier request is a thing of its own: 912 may free a unit from that request
// after it sent the unit for the new one. More counts the incidents beyond
// maxThreads, which are left out.
func (j *Journal) Threads() (threads []Thread, more int) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	over := map[incident.Reference]bool{}
	for _, m := range j.out {
		if m.Incident != nil {
			over[m.Reference] = m.Incident.Status.Terminal() // a split opens it again
		}
	}
	out, at := []Thread{}, map[incident.Reference]int{}
	for n, m := range j.out {
		if j.erased[m.Reference] || over[m.Reference] {
			continue
		}
		i, ok := at[m.Reference]
		if !ok {
			i = len(out)
			at[m.Reference], out = i, append(out, Thread{Reference: m.Reference, Answers: []Message{}})
		}
		switch {
		case m.AmbulanceRequest != nil:
			id, when, published := m.AmbulanceRequest.RequestID, m.OccurredAt, j.outAt[n]
			out[i].RequestID, out[i].RequestedAt, out[i].PublishedAt = &id, &when, &published
			out[i].Received = n < j.readTo || j.pushed[m.ID] == taken
			out[i].NotGiven = n >= max(j.readTo, j.givenTo) && j.pushed[m.ID] == 0 && !when.Before(j.Since)
		case m.Withdrawal != nil:
			out[i].RequestID, out[i].RequestedAt, out[i].PublishedAt = nil, nil, nil
			out[i].Received, out[i].NotGiven = false, false
		}
	}
	more = max(0, len(out)-maxThreads)
	out = out[:len(out)-more]
	type place struct {
		thread  int
		kind    Type
		unit    string
		earlier bool
	}
	newest := map[place]int{}
	for _, m := range j.order {
		i, ok := at[m.Reference]
		if !ok || i >= len(out) || !out[i].counts(m) {
			continue
		}
		p := place{thread: i, kind: m.Type}
		if a := m.Ambulance; a != nil {
			p.unit, p.earlier = a.Unit, a.RequestID != nil && !out[i].stands(m)
			if out[i].stands(m) { // who answers a request has it
				out[i].Answered, out[i].Received, out[i].NotGiven = true, true, false
			}
		}
		if n, ok := newest[p]; !ok {
			newest[p] = len(out[i].Answers)
			out[i].Answers = append(out[i].Answers, m)
		} else if !m.OccurredAt.Before(out[i].Answers[n].OccurredAt) {
			out[i].Answers[n] = m
		}
	}
	for i := range out {
		out[i].trim()
	}
	return out, more
}
