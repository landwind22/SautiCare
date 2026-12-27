package wiring

import (
	"context"
	"errors"
	"log/slog"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/respond"
)

// recogniseWithin bounds the lookup of who is calling, so that a slow one
// leaves Tool 1 most of the callback's 800 ms (spec §7.5).
const recogniseWithin = 250 * time.Millisecond

// Reporter is Tool 1 on USSD (intake.Service).
type Reporter interface {
	HandleUSSD(ctx context.Context, r intake.USSDRequest) (intake.Screen, error)
	Began(ctx context.Context, provider, sessionID string) (bool, error)
}

// ResponderMenu is the responder's own menu (respond.Service).
type ResponderMenu interface {
	Recognise(ctx context.Context, phone pii.Phone) (uuid.UUID, bool, error)
	Menu(ctx context.Context, id uuid.UUID, r intake.USSDRequest) (intake.Screen, error)
}

// FrontDoor serves everyone on one USSD code (ADR-0067). A registered
// responder gets their menu, which can also start a report; every other
// number goes straight to Tool 1. Reporting never waits for recognition: a
// caller Sauti fails to look up is asked the questions.
type FrontDoor struct {
	Report    Reporter
	Responder ResponderMenu
	Log       *slog.Logger
}

// HandleUSSD answers one callback.
func (d FrontDoor) HandleUSSD(ctx context.Context, r intake.USSDRequest) (intake.Screen, error) {
	lctx, cancel := context.WithTimeout(ctx, recogniseWithin)
	id, known, err := d.Responder.Recognise(lctx, r.Phone)
	cancel()
	if err == nil && !known {
		return d.Report.HandleUSSD(ctx, r)
	}
	if err != nil && r.Text == "" {
		d.Log.Error("ussd caller not looked up; asking the emergency questions", "err", err)
		return d.Report.HandleUSSD(ctx, r)
	}
	// A session answering Tool 1 stays there: a number looked up only now
	// must not have "1" for a language taken as "1 Accept".
	began, berr := d.Report.Began(ctx, r.Provider, r.SessionID)
	switch {
	case berr != nil:
		return intake.Screen{}, berr
	case began:
		return d.Report.HandleUSSD(ctx, r)
	case err != nil: // mid-menu: these keys are not answers to Tool 1
		return intake.Screen{}, err
	}
	sc, err := d.Responder.Menu(ctx, id, r)
	if errors.Is(err, respond.ErrReport) {
		return d.Report.HandleUSSD(ctx, r)
	}
	return sc, err
}
