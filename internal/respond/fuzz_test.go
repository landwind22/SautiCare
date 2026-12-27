package respond

import (
	"context"
	"errors"
	"testing"
	"uuid"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/responder"
)

// Whatever a phone or a network sends, the menu answers with one screen that
// every handset can show, or passes the session on to a report (F-71).
func FuzzMenuAlwaysAnswers(f *testing.F) {
	for _, text := range []string{"", "1", "2", "2*6", "3*1", "4", "1*4*2", "1*5", "9*9*1", "*", "**1", "\x00", "1*\xff"} {
		for state := range uint8(4) {
			f.Add(text, state)
		}
	}
	f.Fuzz(func(t *testing.T, text string, state uint8) {
		store := &fakeStore{id: uuid.NewV7(), known: true, alert: pending(responder.RoleTransporter), hasAlert: state%4 != 0, accept: dispatch.Accepted}
		if state%4 == 2 {
			store.alert.Outcome, store.alert.Assigned = dispatch.OutcomeAccepted, true
		}
		s := service(t, store, state%4 == 3)
		sc, err := s.Menu(context.Background(), store.id, intake.USSDRequest{Provider: "at", SessionID: "S", Text: text})
		if errors.Is(err, ErrReport) {
			return
		}
		if err != nil || sc.Text == "" || len(sc.Text) > 160 || !config.IsGSM7(sc.Text) {
			t.Fatalf("%q in state %d: %q, %v", text, state%4, sc.Text, err)
		}
		if len(store.accepted)+len(store.declined)+len(store.available)+len(store.recorded)+len(store.exceptions)+len(store.tool2) > 1 {
			t.Fatalf("%q in state %d changed more than one thing: %+v", text, state%4, store)
		}
	})
}
