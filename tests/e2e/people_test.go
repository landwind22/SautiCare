//go:build integration

package e2e

import (
	"context"
	"slices"
	"testing"

	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/platform/ivr"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/sim"
)

func (r *intakeRig) escalations(t *testing.T, reason string) (n int) {
	t.Helper()
	if err := r.c.Owner(t, pg.StoreOperational).QueryRow(context.Background(), `SELECT count(*) FROM op.incident_events
		WHERE type = 'incident.escalated' AND payload ->> 'reason' = $1`, reason).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// redCall rings the voice line and answers as a red caller, up to the place.
func redCall(t *testing.T, fake *sim.FakeARI, ch string) {
	t.Helper()
	fake.StartCall(ch, "+256772123456")
	for i, d := range []string{"1", "1", "1", "3", "2", "1", "1"} {
		waitFor(t, "a prompt", func() bool { return len(fake.Plays(ch)) > i })
		fake.Press(ch, d)
	}
}

// ADR-0073: with red_to_coordinator on, a red caller is put through as soon as
// the place is known, while responders are alerted. If nobody answers, the call
// comes back and says what it would have said without a coordinator.
func TestARedCallerIsPutThroughWhileRespondersAreAlerted(t *testing.T) {
	r := newIntakeRig(t)
	r.flags.RedToCoordinator = true
	fake := startIVR(t, r)
	redCall(t, fake, "chan-1")
	waitFor(t, "the call to be put through", func() bool { return fake.Continued("chan-1") != "" })
	if got := fake.Continued("chan-1"); got != ivr.FallbackContext+",s,1" {
		t.Errorf("the call went to %s", got)
	}
	p := r.only(t)
	if p.Severity != incident.SevRed || p.T[2] == nil || p.State != incident.StateDispatching {
		t.Errorf("responders are not alerted meanwhile: %+v", p)
	}
	if red, handed := r.escalations(t, incident.ReasonRedReport), r.escalations(t, incident.ReasonVoiceHandedOver); red != 1 || handed != 0 {
		t.Errorf("%d red_report and %d voice_handed_over escalations, want 1 and 0", red, handed)
	}

	before := len(fake.Plays("chan-1"))
	if !fake.NobodyAnswers("chan-1") {
		t.Fatal("the call would not come back")
	}
	waitFor(t, "the call to end", func() bool { return fake.HungUp("chan-1") })
	said := slices.Concat(fake.Plays("chan-1")[before:]...)
	if len(said) == 0 || said[0] != "sauti/en/complete" || !slices.Contains(said, "sauti/digits/"+string(p.Reference[0])) {
		t.Errorf("the caller hears %v, want the closing message with the reference %s", said, p.Reference)
	}
	r.noDrift(t)
}

// With the flag off, the same call goes to nobody and rings nobody.
func TestARedCallerHearsTheClosingMessageToday(t *testing.T) {
	r := newIntakeRig(t)
	fake := startIVR(t, r)
	redCall(t, fake, "chan-1")
	waitFor(t, "the question which number to call back", func() bool { return len(fake.Plays("chan-1")) > 7 })
	fake.Press("chan-1", "1")
	waitFor(t, "the call to end", func() bool { return fake.HungUp("chan-1") })
	if fake.Continued("chan-1") != "" || r.escalations(t, incident.ReasonRedReport) != 0 {
		t.Errorf("continued to %q, %d escalations", fake.Continued("chan-1"), r.escalations(t, incident.ReasonRedReport))
	}
}

// ADR-0073: with silent_to_coordinator on, a caller who presses no key is put
// through, and the coordinator line rings about the call. Off, the call ends.
func TestASilentCallerIsPutThroughToACoordinator(t *testing.T) {
	r := newIntakeRig(t)
	r.flags.SilentToCoordinator = true
	fake := startIVR(t, r)
	fake.StartCall("chan-1", "+256772123456")
	waitFor(t, "the call to be put through", func() bool { return fake.Continued("chan-1") != "" })
	if n := r.escalations(t, incident.ReasonSilentCaller); n != 1 {
		t.Errorf("%d silent_caller escalations, want 1", n)
	}
	if p := r.only(t); p.T[2] != nil {
		t.Errorf("responders were alerted about a call without an answer: %+v", p)
	}
	if fake.NobodyAnswers("chan-1") {
		t.Error("the call comes back, and there is nothing to say to this caller")
	}
}
