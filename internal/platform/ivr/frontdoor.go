package ivr

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/ari"
)

// The front door of Sauti's one toll-free number (ADR-0067). A call goes
// straight to the emergency questions, unless its number has something else
// waiting. Then the caller hears one short prompt first:
//   - A responder on an incident, or a caller whose helper is on the way, can
//     press 1 to be connected to the other person.
//   - A responder who missed Sauti's call and rings back is told to dial the
//     code to answer the alert. Nothing is accepted here: anyone can forge the
//     number an inbound call shows, and the network vouches for a USSD one.
//
// Any other key, silence, a failed lookup or a prompt that was not heard asks
// the emergency questions: the front door never keeps a report from starting.

// Offer is what a number has waiting for it.
type Offer int

const (
	OfferNothing Offer = iota
	OfferConnection
	OfferAlert
)

// offerSound is each offer's prompt, one recording in both languages: the
// language is not known yet.
var offerSound = map[Offer]string{OfferConnection: "sauti/connect-or-report", OfferAlert: "sauti/alert-waiting"}

// BridgeContext is the dialplan context that puts a call through to the
// masked bridge (telephony/asterisk/extensions.conf).
const BridgeContext = "sauti-bridge"

// offerWithin bounds the lookup, so a slow store holds the emergency
// questions back by no more than this.
const offerWithin = time.Second

// DoorStore is the store as the front door sees it (op_ivr).
type DoorStore interface {
	BridgeStore
	// MenuAlert is the alert the responder's USSD menu shows.
	MenuAlert(ctx context.Context, sessionKey []byte, responderID uuid.UUID) (dispatch.ResponderAlert, bool, error)
}

// Offers looks a number up as the bridge and the USSD menu do, so the front
// door offers a connection only when the bridge can make one, and names an
// alert only when the menu can answer it.
func Offers(store DoorStore, keys BridgeKeys) func(ctx context.Context, callID, from string) (Offer, error) {
	return func(ctx context.Context, callID, from string) (Offer, error) {
		r, err := recognise(ctx, store, keys, from)
		switch {
		case err != nil:
			return OfferNothing, err
		case len(r.asResp) > 0 || len(r.asCaller) > 0:
			return OfferConnection, nil
		case r.self == (uuid.UUID{}):
			return OfferNothing, nil
		}
		key := sha256.Sum256([]byte("ivr\x00" + callID))
		a, ok, err := store.MenuAlert(ctx, key[:], r.self)
		if err != nil || !ok || (a.Outcome != dispatch.OutcomePending && !a.Actionable) {
			return OfferNothing, err
		}
		return OfferAlert, nil
	}
}

// offer looks the caller up and plays what waits for them, if anything.
func (c *Controller) offer(ctx context.Context, st *call, from string) {
	if c.opt.Offers == nil {
		return
	}
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offerWithin)
	defer cancel()
	o, err := c.opt.Offers(octx, st.ch, from)
	if err != nil {
		c.log.Error("ivr caller not looked up; asking the emergency questions", "channel", st.ch, "err", err)
		return
	}
	if o != OfferNothing {
		st.offered = o
		c.play(ctx, st, []string{offerSound[o]}, false)
	}
}

// connect leaves the call to the masked bridge.
func (c *Controller) connect(ctx context.Context, st *call) {
	octx, cancel := c.op(ctx)
	defer cancel()
	if err := c.ari.Continue(octx, st.ch, BridgeContext, "s", 1); errors.Is(err, ari.ErrNotInStasis) {
		c.log.Warn("ivr call already left the application", "channel", st.ch)
	} else if err != nil {
		c.log.Error("ivr call not put through to the bridge", "channel", st.ch, "err", err)
		c.handOver(ctx, st)
		return
	}
	st.ended = true
}

// report starts or resumes the emergency questions.
func (c *Controller) report(ctx context.Context, st *call) {
	st.offered = OfferNothing
	octx, cancel := c.op(ctx)
	defer cancel()
	turn, err := c.in.StartIVR(octx, st.ch, st.phone)
	if err != nil {
		c.log.Error("ivr intake failed", "channel", st.ch, "err", err)
		c.handOver(ctx, st)
		return
	}
	st.turn = turn
	c.play(ctx, st, Sounds(turn.Prompt), turn.Prompt.End)
}
