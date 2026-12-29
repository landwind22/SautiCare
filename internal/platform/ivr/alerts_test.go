package ivr

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/responder"
)

type alertARI struct {
	mu         sync.Mutex
	originated []string // endpoints
	args       [][]string
	answered   []string
	plays      [][]string
	pbs        []string // playback IDs, in order
	hungUp     []string
	stopped    []string
	failPlay   bool
	failAnswer bool
	failDial   error // Originate fails, as when the trunk is not registered
	// onOriginate runs before Originate returns the new channel (an answer
	// event handled before the caller stores it).
	onOriginate func(channelID string)
	gone        map[string]bool // channels that no longer exist (ChannelExists)
	failHangup  map[string]bool // channels Asterisk refuses to hang up
	slowPlay    func(sounds []string) bool
	requests    int   // every Play and Hangup request, refused or not
	aborted     int   // slow plays that returned because their context ended
	existsErr   error // ChannelExists fails
	channels    []ari.Channel
	failList    int                         // how many requests for the live channels fail first
	took        time.Duration               // how long Asterisk takes to answer Answer and Play
	losePlay    bool                        // Asterisk plays, but its answer is lost
	stop        func(context.Context) error // StopPlayback's answer
}

func (a *alertARI) ListChannels(context.Context) ([]ari.Channel, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failList > 0 {
		a.failList--
		return nil, errors.New("ari: no answer")
	}
	return slices.Clone(a.channels), nil
}

// request is an HTTP request of the length took.
func (a *alertARI) request(ctx context.Context) error {
	if a.took == 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(a.took):
		return nil
	}
}

func (a *alertARI) StopPlayback(ctx context.Context, pb string) error {
	a.mu.Lock()
	a.stopped = append(a.stopped, pb)
	stop := a.stop
	a.mu.Unlock()
	if stop == nil {
		return nil
	}
	return stop(ctx)
}

func (a *alertARI) Originate(ctx context.Context, endpoint, _ string, args []string, _ time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err // as an HTTP request on an expired context
	}
	a.mu.Lock()
	a.originated = append(a.originated, endpoint)
	a.args = append(a.args, args)
	id := fmt.Sprintf("out-%d", len(a.originated))
	hook, fail := a.onOriginate, a.failDial
	a.mu.Unlock()
	if fail != nil {
		return "", fail
	}
	if hook != nil {
		hook(id)
	}
	return id, nil
}
func (a *alertARI) ChannelExists(_ context.Context, ch string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.existsErr != nil {
		return false, a.existsErr
	}
	return !a.gone[ch], nil
}
func (a *alertARI) Answer(ctx context.Context, ch string) error {
	if err := a.request(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.answered = append(a.answered, ch)
	if a.failAnswer {
		return errors.New("asterisk: answer failed")
	}
	return nil
}
func (a *alertARI) Play(ctx context.Context, ch, pb string, sounds []string) error {
	if a.took > 0 {
		if err := a.request(ctx); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.requests++
	slow := a.slowPlay != nil && a.slowPlay(sounds)
	a.mu.Unlock()
	if slow { // Asterisk does not answer before the request's deadline
		<-ctx.Done()
		a.mu.Lock()
		a.aborted++
		a.mu.Unlock()
		return ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gone[ch] {
		return ari.ErrNotInStasis
	}
	if a.failPlay {
		return errors.New("playback refused")
	}
	if err := ctx.Err(); err != nil {
		return err // as an HTTP request on an expired context
	}
	a.plays = append(a.plays, sounds)
	a.pbs = append(a.pbs, pb)
	if a.losePlay {
		return context.DeadlineExceeded
	}
	return nil
}

// finish reports the last prompt as played to the end.
func (a *alertARI) finish(t *testing.T, h interface{ Handle(context.Context, Event) }, ch string) {
	t.Helper()
	a.mu.Lock()
	pb := a.pbs[len(a.pbs)-1]
	a.mu.Unlock()
	h.Handle(context.Background(), Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: pb})
}

// names copies the names of the prompts played and of those stopped.
func (a *alertARI) names() (played, stopped []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.pbs), slices.Clone(a.stopped)
}

func (a *alertARI) set(f func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f()
}

// played copies the prompts played so far; timer goroutines append to them.
func (a *alertARI) played() [][]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.plays)
}
func (a *alertARI) Hangup(ctx context.Context, ch string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests++
	if a.failHangup[ch] {
		return errors.New("asterisk: hangup failed")
	}
	if err := ctx.Err(); err != nil {
		return err // as an HTTP request on an expired context
	}
	if a.gone[ch] {
		return ari.ErrNotInStasis // 404
	}
	a.hungUp = append(a.hungUp, ch)
	return nil
}

// hangups counts the hang-ups of ch (timers hang up from their own goroutine).
func (a *alertARI) hangups(ch string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, h := range a.hungUp {
		if h == ch {
			n++
		}
	}
	return n
}

type alertStore struct {
	due      []dispatch.VoiceAlert
	alert    dispatch.AnsweredAlert
	answered []uuid.UUID             // the attempts whose calls were answered
	claimed  map[uuid.UUID]uuid.UUID // alert → attempt
	settled  map[uuid.UUID]string
	accept   dispatch.AcceptResult
	accepted int
	declined map[uuid.UUID]string
	outcome  string        // DeclineAlert's answer (default declined)
	took     time.Duration // how long VoiceAttemptAnswered and AcceptAlert take
	failSave error         // AcceptAlert and DeclineAlert fail (the store is down)
	onClaim  func()        // runs when a call is claimed
	hangRead bool          // VoiceAttemptAnswered answers only when its deadline has passed
	hangSave bool          // AcceptAlert waits until its context ends (the store hangs)
}

func (s *alertStore) DueVoiceAlerts(context.Context, time.Duration, int) ([]dispatch.VoiceAlert, error) {
	var out []dispatch.VoiceAlert
	for _, d := range s.due {
		if _, ok := s.claimed[d.AlertID]; !ok {
			out = append(out, d)
		}
	}
	return out, nil
}
func (s *alertStore) BeginAttempt(_ context.Context, alert uuid.UUID, _, channel string) (uuid.UUID, bool, error) {
	if channel != dispatch.ChannelVoice {
		panic("not a voice attempt")
	}
	if id, ok := s.claimed[alert]; ok {
		return id, false, nil
	}
	if s.onClaim != nil {
		s.onClaim()
	}
	id := uuid.NewV7()
	s.claimed[alert] = id
	return id, true, nil
}
func (s *alertStore) FinishAttempt(_ context.Context, att uuid.UUID, status, _ string) (bool, error) {
	s.settled[att] = status
	return true, nil
}
func (s *alertStore) ResponderPhone(_ context.Context, id uuid.UUID) (incident.SealedContact, error) {
	return incident.SealedContact{Sealed: crypto.Sealed{KeyID: "k", Ciphertext: []byte("+256772000301")},
		AAD: crypto.AAD{Store: "operational", Table: "responders", Column: "phone", RowID: id.String()}}, nil
}
func (s *alertStore) VoiceAttemptAnswered(ctx context.Context, attempt uuid.UUID) (dispatch.AnsweredAlert, error) {
	if s.hangRead {
		<-ctx.Done()
		return dispatch.AnsweredAlert{}, ctx.Err()
	}
	time.Sleep(s.took)
	s.answered = append(s.answered, attempt)
	return s.alert, nil
}
func (s *alertStore) AcceptAlert(ctx context.Context, _, _ uuid.UUID) (dispatch.AcceptOutcome, error) {
	if s.failSave != nil {
		return dispatch.AcceptOutcome{}, s.failSave
	}
	if s.hangSave {
		<-ctx.Done()
		return dispatch.AcceptOutcome{}, ctx.Err()
	}
	time.Sleep(s.took)
	if ctx.Err() != nil {
		return dispatch.AcceptOutcome{}, ctx.Err()
	}
	s.accepted++
	return dispatch.AcceptOutcome{Result: s.accept}, nil
}
func (s *alertStore) DeclineAlert(_ context.Context, a, _ uuid.UUID, reason string) (string, error) {
	if s.failSave != nil {
		return "", s.failSave
	}
	s.declined[a] = reason
	return cmp.Or(s.outcome, dispatch.OutcomeDeclined), nil
}

type plainOpener struct{}

func (plainOpener) Open(_ context.Context, s crypto.Sealed, _ crypto.AAD) ([]byte, error) {
	return s.Ciphertext, nil
}

func alertRig(t *testing.T, askReasons bool) (*AlertCalls, *alertARI, *alertStore) {
	t.Helper()
	b, _ := repoForAlerts(t)
	g := gazetteer(t)
	alert := dispatch.AnsweredAlert{AlertID: uuid.NewV7(), IncidentID: uuid.NewV7(), ResponderID: uuid.NewV7(), Role: responder.RoleTransporter,
		Facts: dispatch.MessageFacts{Reference: "1234567894", Severity: incident.SevRed, Category: "trauma", Ward: "w01", Landmark: "w01_market"}}
	st := &alertStore{due: []dispatch.VoiceAlert{{AlertID: alert.AlertID, ResponderID: alert.ResponderID}}, alert: alert,
		claimed: map[uuid.UUID]uuid.UUID{}, settled: map[uuid.UUID]string{}, declined: map[uuid.UUID]string{}, accept: dispatch.Accepted}
	a := &alertARI{}
	c, err := NewAlertCalls(AlertCallsConfig{ARI: a, Store: st, Opener: plainOpener{}, Dial: "PJSIP/{number}@sauti-trunk",
		After: 20 * time.Second, Copy: b.Responder, AskReasons: askReasons, Gazetteer: g})
	if err != nil {
		t.Fatal(err)
	}
	return c, a, st
}

// Scenario 9's voice rung: an alert still unanswered after 20 s is called
// once, to the responder's own number, through the configured trunk; the
// attempt is claimed before the call and settled with its result.
func TestAlertCallsDialDueAlertsOnce(t *testing.T) {
	c, a, st := alertRig(t, false)
	for range 2 {
		if _, err := c.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.originated) != 1 || a.originated[0] != "PJSIP/+256772000301@sauti-trunk" || a.args[0][0] != "alert" {
		t.Fatalf("originated %v %v", a.originated, a.args)
	}
	att := st.claimed[st.alert.AlertID]
	if a.args[0][1] != att.String() || st.settled[att] != "sent" {
		t.Fatalf("attempt %v settled %q", att, st.settled[att])
	}
}

func answer(t *testing.T, c *AlertCalls, a *alertARI, st *alertStore) string {
	t.Helper()
	if _, err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	ch := "out-1"
	c.Handle(context.Background(), Event{Type: EventStasisStart, ChannelID: ch, Args: a.args[0]})
	return ch
}

// The answered call hears the alert (incident number digit by digit,
// colour, category) and the keys; 1 accepts, the result is spoken, the call
// ends; 3 repeats.
func TestAlertCallAccept(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	if len(a.answered) != 1 || len(a.plays) != 1 || !slices.Contains(a.plays[0], "sauti/digits/7") ||
		!slices.Contains(a.plays[0], "sauti/en/alert-colour-red") || !slices.Contains(a.plays[0], "sauti/en/alert-options") {
		t.Fatalf("answered %v plays %v", a.answered, a.plays)
	}
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "3"})
	if len(a.plays) != 2 || !slices.Equal(a.plays[1], a.plays[0]) {
		t.Fatalf("repeat %v", a.plays)
	}
	// A key cuts the prompt being heard: the answer is spoken at once, not
	// queued behind the rest of the alert.
	if !slices.Equal(a.stopped, a.pbs[:1]) {
		t.Fatalf("stopped %v, want the first prompt %v", a.stopped, a.pbs[:1])
	}
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	// C1: the result says where to go — the ward and the landmark — and (I2)
	// the call ends only once it has been heard.
	last := a.plays[len(a.plays)-1]
	if st.accepted != 1 || !slices.Contains(last, "sauti/en/alert-accepted") || !slices.Contains(last, "sauti/en/ward-w01") ||
		!slices.Contains(last, "sauti/en/landmark-w01_market") || !slices.Contains(last, "sauti/digits/4") ||
		last[len(last)-1] != "sauti/en/alert-bridge-instructions" || slices.Contains(a.hungUp, ch) {
		t.Fatalf("accept: %d plays %v hung up %v", st.accepted, a.plays, a.hungUp)
	}
	c.Handle(context.Background(), Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: "another"})
	if slices.Contains(a.hungUp, ch) {
		t.Fatal("hung up on another prompt's end")
	}
	a.finish(t, c, ch)
	if !slices.Contains(a.hungUp, ch) {
		t.Fatal("not hung up after the result was heard")
	}
}

// Simultaneous acceptances (Scalable MVP Stack, §Edge cases, row 11): the
// responder who loses on a voice alert hears that the incident is taken, is
// told nothing of where to go, and the call ends.
func TestALateVoiceAcceptHearsAlreadyTaken(t *testing.T) {
	c, a, st := alertRig(t, false)
	st.accept = dispatch.AlreadyTaken
	ch := answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	if last := a.plays[len(a.plays)-1]; st.accepted != 1 || !slices.Equal(last, []string{"sauti/en/alert-already-taken"}) {
		t.Fatalf("accepts %d, last play %v: want only the already-taken prompt", st.accepted, last)
	}
	a.finish(t, c, ch)
	if !slices.Contains(a.hungUp, ch) {
		t.Fatal("not hung up after the already-taken prompt")
	}
}

// A landmark that is not in the gazetteer in force (free text) is never
// spoken; a result prompt that cannot be played ends the call at once.
func TestAlertCallResultEdges(t *testing.T) {
	c, a, st := alertRig(t, false)
	st.alert.Facts.Landmark = "behind the big tree"
	ch := answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	for _, s := range a.plays[len(a.plays)-1] {
		if strings.Contains(s, "landmark-") {
			t.Fatalf("free-text landmark spoken: %v", a.plays)
		}
	}
	c, a, st = alertRig(t, false)
	ch = answer(t, c, a, st)
	a.failPlay = true
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	if !slices.Contains(a.hungUp, ch) {
		t.Fatal("unplayable result left the call open")
	}
}

// 2 declines: before the amendment with no reason; after it, the role's
// closed list is spoken and the key picks the reason (scenario 10 by voice).
func TestAlertCallDecline(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
	a.finish(t, c, ch)
	if r, ok := st.declined[st.alert.AlertID]; !ok || r != "" || !slices.Contains(a.hungUp, ch) {
		t.Fatalf("protocol decline %v hung up %v", st.declined, a.hungUp)
	}
	c, a, st = alertRig(t, true)
	ch = answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
	begin(t, c, a, ch)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "3"})
	if st.declined[st.alert.AlertID] != "bike_or_fuel" {
		t.Fatalf("declined %v", st.declined)
	}
}

// F-27: a key records the reason that was heard with it, in whatever order the
// configured list has them.
func TestVoiceDeclineReasonsFollowTheConfiguredList(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		for k := 1; k <= 6; k++ {
			c, a, st := alertRig(t, true)
			reasons := slices.Clone(c.c.Copy.DeclineReasons["transporter"])
			if reversed {
				slices.Reverse(reasons)
			}
			c.c.Copy.DeclineReasons = map[string][]config.DeclineReason{"transporter": reasons}
			ch := answer(t, c, a, st)
			c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
			begin(t, c, a, ch)
			heard := a.plays[len(a.plays)-1]
			at := slices.Index(heard, fmt.Sprintf("sauti/en/press-%d", k))
			if len(heard) != 1+2*len(reasons) || heard[0] != "sauti/en/decline-why" || at < 0 {
				t.Fatalf("the reasons are said as %v", heard)
			}
			c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: strconv.Itoa(k)})
			if got := st.declined[st.alert.AlertID]; heard[at+1] != "sauti/en/decline-reason-"+got || got != reasons[k-1].Code {
				t.Errorf("reversed %v, key %d: recorded %q after %q", reversed, k, got, heard[at+1])
			}
		}
	}
}

// A menu that Asterisk refused was not heard, so no key can mean one of its reasons.
func TestRefusedReasonsTakeNoKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		a.failPlay = true
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
		after(c.c.NoInput + time.Second)
		if a.requests != 3 { // the alert, and the reasons twice
			t.Fatalf("%d requests to Asterisk, want 3", a.requests)
		}
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if len(st.declined) != 0 || st.accepted != 0 {
			t.Fatalf("declined %v, accepted %d", st.declined, st.accepted)
		}
	})
}

// Silence at the reasons says the reasons again, not the alert: a key then still
// means a reason.
func TestSilenceAtTheReasonsSaysThemAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
		after(c.c.PromptMax + c.c.NoInput + time.Second)
		if len(a.plays) != 3 || !slices.Equal(a.plays[2], a.plays[1]) {
			t.Fatalf("heard %v", a.plays)
		}
		if !slices.Equal(a.stopped, a.pbs[:2]) { // it may still have been playing
			t.Fatalf("stopped %v of %v", a.stopped, a.pbs)
		}
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if len(st.declined) != 0 || st.accepted != 0 {
			t.Fatalf("a key from before the menu began: declined %v, accepted %d", st.declined, st.accepted)
		}
		begin(t, c, a, ch)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.declined[st.alert.AlertID] != "carrying_passenger" || st.accepted != 0 {
			t.Fatalf("declined %v, accepted %d", st.declined, st.accepted)
		}
	})
}

// ADR-0029 rule 1: * goes back from the reasons to the alert, and nothing is
// recorded. In the alert it says it again.
func TestStarInTheReasonsListReturnsToTheAlert(t *testing.T) {
	c, a, st := alertRig(t, true)
	ch := answer(t, c, a, st)
	for _, k := range []string{"2", "*", "*"} {
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: k})
		begin(t, c, a, ch)
	}
	if len(a.plays) != 4 || !slices.Equal(a.plays[2], a.plays[0]) || !slices.Equal(a.plays[3], a.plays[0]) || len(st.declined) != 0 {
		t.Fatalf("heard %v, declined %v", a.plays, st.declined)
	}
	c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	if st.accepted != 1 {
		t.Fatal("1 does not accept after the way back")
	}
}

// A menu that Asterisk does not stop plays on, and its keys keep their meaning: a
// 1 that follows * is a reason, not an acceptance. The key works when it is pressed
// again. A menu that had already ended is no failure.
func TestAMenuThatPlaysOnKeepsItsKeys(t *testing.T) {
	refused := func(context.Context) error { return errors.New("ari: no answer") }
	c, a, st := alertRig(t, true)
	ch := answer(t, c, a, st)
	press := func(k string, stop func(context.Context) error) {
		a.stop = stop
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: k})
		begin(t, c, a, ch)
	}
	press("2", refused)
	press("3", refused)
	press("*", refused)
	st.failSave = errors.New("store down")
	press("1", refused)
	st.failSave = nil
	if len(a.plays) != 1 || len(a.stopped) != 4 || len(slices.Compact(slices.Clone(a.stopped))) != 1 {
		t.Fatalf("another menu follows an alert that still plays: %v, stopped %v", a.plays, a.stopped)
	}
	press("2", nil)
	press("*", refused)
	press("*", func(context.Context) error { return ari.ErrNotInStasis })
	press("2", nil)
	press("*", refused)
	press("1", refused)
	want := c.c.Copy.DeclineReasons[string(st.alert.Role)][0].Code
	if len(a.plays) != 5 || st.accepted != 0 || st.declined[st.alert.AlertID] != want {
		t.Errorf("heard %v, accepted %d, declined %q; want %q", a.plays, st.accepted, st.declined, want)
	}
}

// begin is Asterisk's word that the last prompt has begun.
func begin(t *testing.T, c *AlertCalls, a *alertARI, ch string) {
	t.Helper()
	c.Handle(t.Context(), Event{Type: EventPlaybackStarted, ChannelID: ch, PlaybackID: a.pbs[len(a.pbs)-1]})
}

// A key that was pressed before the other menu began was meant for the one before. It
// waited while Asterisk stopped the prompt, and counts for neither.
func TestAKeyBeforeTheOtherMenuBeginsDoesNotCount(t *testing.T) {
	for _, way := range [][]string{{"2"}, {"2", "*"}} {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		for i, k := range way {
			if i > 0 {
				begin(t, c, a, ch)
			}
			c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: k})
		}
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.accepted != 0 || len(st.declined) != 0 || len(a.plays) != 1+len(way) {
			t.Fatalf("%v: accepted %d, declined %v, heard %v", way, st.accepted, st.declined, a.plays)
		}
		// Its beginning can be lost with the event stream: its end says the same.
		c.Handle(t.Context(), Event{Type: []string{EventPlaybackStarted, EventPlaybackFinished}[len(way)-1], ChannelID: ch, PlaybackID: a.pbs[len(a.pbs)-1]})
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.accepted+len(st.declined) != 1 {
			t.Errorf("%v: a key counts for nothing once the menu has begun", way)
		}
	}
}

// The end of a menu that plays on is never reported, and the call ends all the same.
func TestAMenuThatPlaysOnDoesNotHoldTheLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		a.stop = func(context.Context) error { return errors.New("ari: no answer") }
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "3"})
		after(2*(c.c.PromptMax+c.c.NoInput) + time.Second)
		if n := len(a.plays); n != 2 || !strings.HasSuffix(a.plays[1][0], "alert-no-input-closing") {
			t.Errorf("heard %v; want the alert, then the closing words", a.plays)
		}
		after(c.c.PromptMax + c.c.NoInput)
		if len(a.hungUp) == 0 {
			t.Error("the line stays open")
		}
	})
}

// Asterisk takes the whole time of a request to stop the prompt, and the answer is
// still recorded.
func TestASlowStopDoesNotTakeTheAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, true)
		ch := answer(t, c, a, st)
		a.stop = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.accepted != 1 {
			t.Error("the acceptance is lost")
		}
	})
}

func repoForAlerts(t *testing.T) (config.Bundle, error) {
	t.Helper()
	b, err := config.Load(os.DirFS("../../../config"))
	if err != nil {
		t.Fatal(err)
	}
	return b, nil
}

// CodeRabbit PR #11 (4560453615): a key the menu being heard does not offer
// leaves its prompt playing (no silence): 9 during the alert, 9 during the
// reasons. Valid keys still cut the prompt.
func TestAnInvalidKeyDoesNotCutTheAlertPrompt(t *testing.T) {
	c, a, st := alertRig(t, true)
	ch := answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "9"})
	if len(a.stopped) != 0 || len(a.plays) != 1 || st.accepted != 0 {
		t.Fatalf("invalid key during the alert: stopped %v plays %d", a.stopped, len(a.plays))
	}
	c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
	if !slices.Equal(a.stopped, a.pbs[:1]) || len(a.plays) != 2 {
		t.Fatalf("2 did not cut the alert for the reasons: stopped %v plays %v", a.stopped, a.plays)
	}
	begin(t, c, a, ch)
	for _, k := range []string{"9", "0", "#"} {
		c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: k})
	}
	if len(a.stopped) != 1 || len(st.declined) != 0 {
		t.Fatalf("invalid keys during the reasons: stopped %v declined %v", a.stopped, st.declined)
	}
}

// An alert whose recording failed to play was never heard: the call ends
// rather than waiting for a key, and nothing is recorded as an answer; the
// alert stays pending for the rest of the ladder (F-03).
func TestAFailedAlertPromptHangsUp(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	c.Handle(context.Background(), Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: a.pbs[0], PlaybackState: ari.PlaybackFailed})
	if a.hangups(ch) != 1 || st.accepted != 0 || len(st.declined) != 0 {
		t.Fatalf("hangups %d accepted %d declined %v", a.hangups(ch), st.accepted, st.declined)
	}
}

// ADR-0029 rule 2: an answered alert call that hears no key is told the
// alert once more, then a short closing prompt, then the line is freed.
// Nothing is recorded as an answer: the alert stays pending for the ladder.
func TestAnUnansweredAlertCallRepeatsThenHangsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		first := a.played()[0]
		a.finish(t, c, ch) // heard to the end; no key
		time.Sleep(10*time.Second - time.Millisecond)
		synctest.Wait()
		if len(a.played()) != 1 {
			t.Fatalf("replayed before the no-input time: %v", a.played())
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if len(a.played()) != 2 || !slices.Equal(a.played()[1], first) {
			t.Fatalf("plays %v, want the alert again", a.played())
		}
		a.finish(t, c, ch)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if last := a.played()[len(a.played())-1]; !slices.Equal(last, []string{"sauti/en/alert-no-input-closing"}) || a.hangups(ch) != 0 {
			t.Fatalf("plays %v hangups %d", a.played(), a.hangups(ch))
		}
		a.finish(t, c, ch)
		if a.hangups(ch) != 1 || st.accepted != 0 || len(st.declined) != 0 {
			t.Fatalf("hangups %d accepted %d declined %v", a.hangups(ch), st.accepted, st.declined)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(a.played()) != 3 {
			t.Fatalf("played on after closing: %v", a.played())
		}
	})
}

// PR #14 review: an answer the store refuses must not leave the answered
// line open: the menu is heard again, so its no-input time (and then the
// closing prompt) bounds the call.
func TestARefusedAnswerReplaysTheMenu(t *testing.T) {
	for _, digit := range []string{"1", "2"} {
		c, a, st := alertRig(t, false)
		st.failSave = errors.New("store down")
		ch := answer(t, c, a, st)
		c.Handle(context.Background(), Event{Type: EventDTMF, ChannelID: ch, Digit: digit})
		if p := a.played(); len(p) != 2 || !slices.Equal(p[1], p[0]) {
			t.Fatalf("key %s: plays %v, want the menu again", digit, p)
		}
	}
}

// PR #14 review: when the outbound leader's term ends, its calls' no-input
// timers stop: a timer from the old term never plays or closes a call the
// new leader may be serving.
func TestTheLeaderTermEndStopsTheAlertTimers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		a.finish(t, c, ch) // the menu heard: the no-input time runs
		c.forget()
		time.Sleep(time.Minute)
		synctest.Wait()
		if p := a.played(); len(p) != 1 || a.hangups(ch) != 0 {
			t.Fatalf("plays %d hangups %d after the term ended", len(p), a.hangups(ch))
		}
	})
}

// PR #14 review: an answer the store times out on used up the operation's
// deadline; the menu is replayed on a fresh one, so the call goes on.
func TestARefusedAnswerAfterAStoreTimeoutStillReplays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		st.hangSave = true
		ch := answer(t, c, a, st)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if p := a.played(); len(p) != 2 || !slices.Equal(p[1], p[0]) {
			t.Fatalf("plays %d after the timed-out answer, want the menu again", len(p))
		}
	})
}

// PR #14 review: if the replayed menu cannot even start, the call still ends:
// the no-input time is armed without it, the menu is tried once more, and the
// closing prompt (or, if it too cannot play, the hang-up) follows.
func TestARefusedAnswerWhoseReplayCannotPlayStillHangsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		st.failSave = errors.New("store down")
		ch := answer(t, c, a, st)
		a.mu.Lock()
		a.failPlay = true
		a.mu.Unlock()
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		time.Sleep(time.Minute)
		synctest.Wait()
		if a.hangups(ch) != 1 {
			t.Fatalf("hangups %d: the call stayed open", a.hangups(ch))
		}
	})
}

// PR #14 review (round 3): an alert call whose prompts' end events are all
// lost (the event stream reconnecting) still closes. Each prompt arms a
// fallback longer than any recording (PromptMax + NoInput) when it is
// requested: the menu is heard again, then the closing prompt, then the line
// is freed.
func TestALostEndOfAnAlertPromptStillCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		for i, want := range []int{2, 3} {
			time.Sleep(40*time.Second + time.Millisecond)
			synctest.Wait()
			if n := len(a.played()); n != want {
				t.Fatalf("step %d: plays %d, want %d", i, n, want)
			}
		}
		time.Sleep(40*time.Second + time.Millisecond)
		synctest.Wait()
		if a.hangups(ch) != 1 || st.accepted != 0 {
			t.Fatalf("hangups %d accepted %d: the call stayed open", a.hangups(ch), st.accepted)
		}
	})
}

// PR #14 review (round 3): a closing prompt whose playback request uses up
// its deadline is followed by a hang-up on a fresh deadline, so the hang-up
// is not refused and the call does not stay open.
func TestAClosingPromptThatTimesOutStillHangsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		a.mu.Lock()
		a.slowPlay = func(sounds []string) bool { return slices.Contains(sounds, "sauti/en/alert-accepted") }
		a.mu.Unlock()
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if st.accepted != 1 || a.hangups(ch) != 1 {
			t.Fatalf("accepted %d hangups %d: the result could not play and the call stayed open", st.accepted, a.hangups(ch))
		}
	})
}

// requested counts the Play and Hangup requests made so far.
func (a *alertARI) requested() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.requests
}

// refuseHangup makes Asterisk refuse (or take again) the hang-up of ch.
func (a *alertARI) refuseHangup(ch string, refuse bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failHangup == nil {
		a.failHangup = map[string]bool{}
	}
	a.failHangup[ch] = refuse
}

// PR #14 review (round 5): the hang-up after the closing prompt is refused
// (Asterisk briefly unreachable). It is tried again until it is taken.
func TestARefusedFinalHangUpIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"}) // accepted: the result plays
		a.refuseHangup(ch, true)
		a.finish(t, c, ch) // the result heard: the hang-up is refused
		a.refuseHangup(ch, false)
		time.Sleep(hangupRetry)
		synctest.Wait()
		if a.hangups(ch) != 1 {
			t.Fatal("the call stayed open after a refused hang-up")
		}
	})
}

// PR #14 review (round 5): a hang-up refused for good is given up after
// hangupGiveUp, not tried for ever.
func TestAFinalHangUpRefusedForGoodIsGivenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		a.refuseHangup(ch, true)
		before := a.requested()
		a.finish(t, c, ch)
		time.Sleep(hangupGiveUp + time.Second)
		synctest.Wait()
		tried := a.requested() - before
		time.Sleep(10 * hangupGiveUp)
		synctest.Wait()
		if tried < 2 || a.requested()-before != tried {
			t.Fatalf("hang-ups tried %d within the bound, %d in all: want retries, then none", tried, a.requested()-before)
		}
	})
}

// PR #14 review (round 5): leadership is lost while a timer's request is
// blocked in Asterisk (the replayed menu). The request is aborted with the
// term, not left to its own timeout, and nothing further is requested.
func TestLeadershipLostAbortsATimersRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, _ := alertRig(t, false)
		if _, err := c.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		lead, lost := context.WithCancel(t.Context())
		ch := "out-1"
		c.Handle(lead, Event{Type: EventStasisStart, ChannelID: ch, Args: a.args[0]})
		a.mu.Lock()
		a.slowPlay = func([]string) bool { return true }
		a.mu.Unlock()
		c.Handle(lead, Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: ch + "-a1"}) // the menu heard: the no-input time runs
		time.Sleep(c.c.NoInput)                                                                   // the replay is requested and hangs
		synctest.Wait()
		before := a.requested()
		lost()
		synctest.Wait()
		a.mu.Lock()
		aborted := a.aborted
		a.mu.Unlock()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if aborted != 1 || a.requested() != before {
			t.Fatalf("aborted %d, requests after the loss %d: want the blocked request aborted at once and nothing more", aborted, a.requested()-before)
		}
	})
}

// PR #14 review (round 5): leadership is lost while the no-input closing
// prompt's request is blocked. The request is aborted, and the closing
// path requests no fresh hang-up after the loss.
func TestLeadershipLostDuringTheClosingPromptHangsUpNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, _ := alertRig(t, false)
		if _, err := c.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		lead, lost := context.WithCancel(t.Context())
		ch := "out-1"
		c.Handle(lead, Event{Type: EventStasisStart, ChannelID: ch, Args: a.args[0]})
		a.mu.Lock()
		a.slowPlay = func(sounds []string) bool { return slices.Contains(sounds, "sauti/en/alert-no-input-closing") }
		a.mu.Unlock()
		c.Handle(lead, Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: ch + "-a1"})
		time.Sleep(c.c.NoInput) // the menu again
		synctest.Wait()
		c.Handle(lead, Event{Type: EventPlaybackFinished, ChannelID: ch, PlaybackID: ch + "-a2"})
		time.Sleep(c.c.NoInput) // the closing prompt is requested and hangs
		synctest.Wait()
		before := a.requested()
		lost()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if a.requested() != before || a.hangups(ch) != 0 {
			t.Fatalf("requests after the loss %d, hang-ups %d: want none", a.requested()-before, a.hangups(ch))
		}
	})
}

// F-24: a call answered after the alert has its answer says that answer and
// ends. It never plays the alert as if it were live, and no key changes it.
func TestAnAlertThatHasItsAnswerIsNotSaidAsLive(t *testing.T) {
	b := "sauti/en/"
	where := slices.Concat([]string{b + "alert-accepted"}, spokenRef, []string{b + "ward-w01", b + "landmark-w01_market", b + "alert-bridge-instructions"})
	for settled, want := range map[dispatch.AcceptResult][]string{
		dispatch.Accepted:        where, // by USSD, before the call was answered
		dispatch.AlreadyDeclined: {b + "alert-declined"},
		dispatch.AlreadyTaken:    {b + "alert-already-taken"},
		dispatch.NoLongerNeeded:  {b + "alert-no-longer-needed"},
	} {
		c, a, st := alertRig(t, false)
		st.alert.Settled = settled
		ch := answer(t, c, a, st)
		for _, digit := range []string{"1", "2", "3"} {
			c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: digit})
		}
		if p := a.played(); len(p) != 1 || !slices.Equal(p[0], want) || st.accepted != 0 || len(st.declined) != 0 {
			t.Fatalf("%s: plays %v, accepted %d, declined %v; want only %v", settled, p, st.accepted, st.declined, want)
		}
		a.finish(t, c, ch)
		if a.hangups(ch) != 1 {
			t.Fatalf("%s: the call stayed open", settled)
		}
	}
}

// F-24: a decline recorded while the alert was being heard stands: 1 says so.
func TestAcceptingAfterADeclineSaysItIsDeclined(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	st.accept = dispatch.AlreadyDeclined
	c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
	if p := a.played(); !slices.Equal(p[len(p)-1], []string{"sauti/en/alert-declined"}) {
		t.Fatalf("plays %v", p)
	}
}

// A lapsed alert whose role is still open is live. A late 2 hears its own
// answer, as on USSD: "no longer needed" would not be true.
func TestDecliningALapsedAlertHearsTheDecline(t *testing.T) {
	c, a, st := alertRig(t, false)
	st.outcome = dispatch.OutcomeNoResponse
	ch := answer(t, c, a, st)
	c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
	if p := a.played(); !slices.Equal(p[len(p)-1], []string{"sauti/en/alert-declined"}) {
		t.Fatalf("plays %v", p)
	}
}

// F-30: an answered call is recorded on its attempt.
func TestAnAnsweredAlertCallIsRecorded(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	a.finish(t, c, ch)
	if want := st.claimed[st.alert.AlertID]; !slices.Equal(st.answered, []uuid.UUID{want}) {
		t.Fatalf("answered %v, want the attempt %v once", st.answered, want)
	}
}

// An alert call that Asterisk would not answer is not left open in silence.
func TestAnAlertCallThatCannotBeAnsweredStillSaysTheAlert(t *testing.T) {
	c, a, st := alertRig(t, false)
	a.failAnswer = true
	answer(t, c, a, st)
	if p := a.played(); len(p) != 1 || !slices.Contains(p[0], "sauti/en/alert-options") {
		t.Fatalf("plays %v", p)
	}
}

// A slow database takes nothing from what the responder hears: an answer that
// it records just in time is still said, and so is the alert itself.
func TestASlowDatabaseDoesNotCutTheWordsOfAnAlertCall(t *testing.T) {
	const slow, asterisk = 2900 * time.Millisecond, 200 * time.Millisecond
	for name, settled := range map[string]dispatch.AcceptResult{"live": "", "taken": dispatch.AlreadyTaken} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, a, st := alertRig(t, false)
				st.alert.Settled, st.took, a.took = settled, slow, asterisk
				began := time.Now()
				ch := answer(t, c, a, st)
				if n := len(a.played()); n != 1 || len(a.answered) != 1 || time.Since(began) > 4*time.Second || a.hangups(ch) != 0 {
					t.Fatalf("%d prompts and %d hang-ups after %s", n, a.hangups(ch), time.Since(began))
				}
				if settled != "" {
					return
				}
				c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
				if p := a.played(); st.accepted != 1 || len(p) != 2 || p[1][0] != "sauti/en/alert-accepted" || a.hangups(ch) != 0 {
					t.Fatalf("accepted %d, heard %v, hung up %d", st.accepted, p, a.hangups(ch))
				}
			})
		})
	}
}

// The responder accepts by code while the call is open, and then presses 2.
// They are assigned, so they do not hear that nobody needs them.
func TestDecliningAfterAnAcceptanceSaysItIsAccepted(t *testing.T) {
	c, a, st := alertRig(t, false)
	ch := answer(t, c, a, st)
	st.outcome, st.alert.Settled = dispatch.OutcomeAccepted, dispatch.Accepted
	c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
	if p := a.played()[1]; p[0] != "sauti/en/alert-accepted" {
		t.Fatalf("heard %v", p)
	}
}

// The alert had an answer, or lapsed, and then the incident ended or another
// responder took the role. Key 2 on the open call hears what is true now, not
// what the alert was.
func TestDecliningSaysWhatIsTrueNow(t *testing.T) {
	for _, outcome := range []string{dispatch.OutcomeAccepted, dispatch.OutcomeNoResponse} {
		for settled, want := range map[dispatch.AcceptResult]string{dispatch.NoLongerNeeded: "alert-no-longer-needed", dispatch.AlreadyTaken: "alert-already-taken"} {
			c, a, st := alertRig(t, false)
			ch := answer(t, c, a, st)
			st.outcome, st.alert.Settled = outcome, settled
			c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
			if p := a.played(); len(p) != 2 || !slices.Equal(p[1], []string{"sauti/en/" + want}) {
				t.Errorf("%s, now %s: heard %v", outcome, settled, p[1:])
			}
		}
	}
}

// The store says that the alert had an answer, and then fails. The responder
// hears the alert again, not words that may be wrong.
func TestADeclineWhoseAlertCannotBeReadAgainSaysTheMenu(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		st.outcome, st.hangRead = dispatch.OutcomeAccepted, true
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "2"})
		if p := a.played(); len(p) != 2 || !slices.Equal(p[1], p[0]) || a.hangups(ch) != 0 {
			t.Errorf("heard %v, hung up %d", p, a.hangups(ch))
		}
	})
}

// A key that waits when the term ends still counts, and its answer is said. No
// timer of this process touches the call after that: it is the next leader's.
func TestAnAlertKeyAfterTheTermArmsNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		ch := answer(t, c, a, st)
		term, end := context.WithCancel(t.Context())
		end()
		c.Handle(context.WithValue(context.WithoutCancel(term), termKey{}, term), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		after(time.Hour)
		if n := len(a.played()); st.accepted != 1 || n != 2 || a.hangups(ch) != 0 {
			t.Errorf("accepted %d, plays %d, hung up %d", st.accepted, n, a.hangups(ch))
		}
	})
}

// Asterisk plays the alert, but its answer is lost: the prompt is stopped before
// the alert is said again, and a key still counts.
func TestALostAnswerToAnAlertPromptIsNotSaidTwice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, a, st := alertRig(t, false)
		a.losePlay = true
		ch := answer(t, c, a, st)
		a.losePlay = false
		c.Handle(t.Context(), Event{Type: EventDTMF, ChannelID: ch, Digit: "1"})
		if !slices.Equal(a.stopped, a.pbs[:1]) || st.accepted != 1 {
			t.Fatalf("stopped %v of %v, accepted %d", a.stopped, a.pbs, st.accepted)
		}
	})
}

// The term ends just after a call was claimed. It is the only call about that
// alert, or to that health centre, so it is placed all the same.
func TestAClaimedCallIsPlacedWhenTheTermEnds(t *testing.T) {
	c, a, st := alertRig(t, false)
	term, end := context.WithCancel(t.Context())
	st.onClaim = end
	if _, err := c.RunOnce(term); err != nil || len(a.originated) != 1 {
		t.Fatalf("alert: placed %v (%v)", a.originated, err)
	}
	fa, fs := &alertARI{}, &forwardStore{claimed: map[string]bool{}, due: []dispatch.ForwardCall{{IncidentID: uuid.NewV7(), FacilityID: gazetteer(t).Facilities[0].ID}}}
	fc, err := NewForwardCalls(ForwardCallsConfig{ARI: fa, Store: fs, Dial: "PJSIP/{number}@sauti-trunk", Gazetteer: gazetteer(t)})
	if err != nil {
		t.Fatal(err)
	}
	term, fs.onClaim = context.WithCancel(t.Context())
	if _, err := fc.RunOnce(term); err != nil || len(fa.originated) != 1 {
		t.Fatalf("health centre: placed %v (%v)", fa.originated, err)
	}
}
