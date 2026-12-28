package ivr

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/platform/ari"
	"sautihealth.com/sauti/internal/platform/metrics"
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
// masked bridge (telephony/asterisk/extensions.conf). A dialplan that has it
// names it when it hands a call over. An older one does not, and a caller
// sent to a context that is not there would be cut off, so nothing is offered.
const BridgeContext = "sauti-bridge"

// offerWithin bounds the lookup, so a slow store holds the emergency
// questions back by no more than this.
const offerWithin = time.Second

// doorOpTimeout bounds the work done off the call's path.
const doorOpTimeout = 3 * time.Second

// offerMax bounds an offer, from its prompt to the end of the silence after it.
// The questions begin then, also if Asterisk says late, or never, that the prompt
// began or ended.
const offerMax = 46 * time.Second

// offeredMax is longer than an offer keeps a caller from the questions: the
// lookup, offerMax, and three operations (the prompt is stopped, is the caller
// still there, and the start of the questions).
const offeredMax = time.Minute

// OffersFunc finds what waits for a caller's number, and the incident it is
// about, if any. An error means that there may be more than was found.
type OffersFunc func(ctx context.Context, from string) (Offer, uuid.UUID, error)

// DoorStore is the store as the front door sees it (op_ivr).
type DoorStore interface {
	BridgeStore
	// AlertWaits reports an alert that the responder's USSD menu can answer.
	AlertWaits(ctx context.Context, responderID uuid.UUID) (bool, error)
	// ReportWaits reports whether nobody has accepted the report yet and its caller
	// cannot go on with it: it was finished, or they did nothing in it within window.
	ReportWaits(ctx context.Context, r dispatch.OpenReport, window time.Duration) (bool, error)
}

// Offers looks a number up as the bridge and the USSD menu do, so the front
// door offers a connection only when the bridge can make one, and names an
// alert only when the menu can answer it. With a connection it returns the
// incident that the connection is about.
//
// A caller who rings back because nobody has accepted their report is asked
// the questions like anyone else, so the line does not say that they reported.
// Each report of theirs that waits rings the coordinator line, also if they have a
// helper for another one: Sauti cannot know which one they ring about. That is
// worked out beside the call, so the wait does not say it either, and a look that is
// slow or fails does not cost them the coordinator. resume is how long a caller can
// go on with an unfinished report, and failed counts the reports that could not ring.
func Offers(store DoorStore, keys BridgeKeys, resume time.Duration, beside *sync.WaitGroup, failed *metrics.Counter, log *slog.Logger) OffersFunc {
	return func(ctx context.Context, from string) (Offer, uuid.UUID, error) {
		r, err := recognise(ctx, store, keys, from)
		// The reports as they are before the questions, which can finish one at once.
		// The look for an alert comes later: if it is slow, it hides no report.
		open, openErr := r.openReports(ctx, store)
		offer, about := OfferNothing, uuid.UUID{}
		if targets := slices.Concat(r.asResp, r.asCaller); err == nil && len(targets) > 0 {
			offer, about = OfferConnection, targets[0].IncidentID
		} else if r.self != (uuid.UUID{}) {
			waits, alertErr := store.AlertWaits(ctx, r.self)
			if waits && alertErr == nil {
				offer = OfferAlert
			}
			err = errors.Join(err, alertErr)
		}
		// The questions ask the store again whether a report can go on. One that
		// runs out before they do counts as waiting: the coordinator rings once too
		// often, never not at all.
		margin := doorOpTimeout
		if offer != OfferNothing {
			margin = offeredMax
		}
		beside.Go(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), doorOpTimeout)
			defer cancel()
			lost := func(err error, args ...any) {
				count(failed)
				log.Error("ivr repeat call not escalated", append(args, "err", err)...)
			}
			if openErr != nil { // look again: this call may have finished one by then, and it rings
				if err := persist(ctx, func() (err error) { open, err = r.openReports(ctx, store); return err }); err != nil {
					lost(err)
					return
				}
			}
			var each sync.WaitGroup
			defer each.Wait()
			for _, report := range open {
				if !report.Unaccepted {
					continue
				}
				window := resume - margin
				if window <= 0 { // any report may run out meanwhile
					report.Finished, window = true, resume
				}
				each.Go(func() {
					if err := persist(ctx, func() error { return escalateWaiting(ctx, store, report, window) }); err != nil {
						lost(err, "incident", report.IncidentID)
					}
				})
			}
		})
		return offer, about, err
	}
}

// escalateWaiting rings the coordinator line about a report that waits: one that
// was finished before this call, or one that its caller cannot go on with. If
// they go on with it meanwhile, that is their latest word in it, and it has not
// waited.
func escalateWaiting(ctx context.Context, store DoorStore, r dispatch.OpenReport, window time.Duration) error {
	if waits, err := store.ReportWaits(ctx, r, window); err != nil || !waits {
		return err
	}
	return store.Escalate(ctx, r.IncidentID, incident.ReasonBridgeUnanswered, quietScope, quietWindow)
}

// retryAfter is the pause between two tries at work beside a call.
const retryAfter = 300 * time.Millisecond

// persist tries until it succeeds or ctx ends, and returns the last error.
func persist(ctx context.Context, try func() error) error {
	for {
		err := try()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(retryAfter):
		}
	}
}

// offer looks the caller up, plays what waits for them and reports whether
// anything did.
func (c *Controller) offer(ctx context.Context, st *call, e Event) bool {
	if c.opt.Offers == nil || !slices.Contains(e.Args, BridgeContext) {
		return false
	}
	octx, cancel := context.WithTimeout(context.WithoutCancel(ctx), offerWithin)
	defer cancel()
	o, id, err := c.opt.Offers(octx, e.CallerNumber)
	if err != nil {
		count(c.opt.LookupFailures)
		c.log.Error("ivr caller not looked up in full", "channel", st.ch, "offers", o, "err", err)
	}
	if o == OfferNothing {
		return false
	}
	st.offered, st.offerEnds = o, time.Now().Add(offerMax)
	st.turn.Call.IncidentID = id // escalated if the call has to be handed over from here
	c.play(ctx, st, []string{offerSound[o]}, false)
	return true
}

// undecided goes on to the emergency questions after an offer that nobody
// answered, or that was not heard. The caller may have left without Sauti being
// told (the event stream was down), and they reported nothing. Asterisk knows;
// if it cannot say, the questions are asked.
func (c *Controller) undecided(ctx context.Context, st *call) {
	if st.playing || !st.started { // or the first question waits behind it, and takes no key
		c.stopPlayback(ctx, st)
	}
	if c.gone(ctx, st) {
		c.leftAtDoor(st)
		return
	}
	c.report(ctx, st)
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
	st.turn = intake.IVRTurn{Call: intake.IVRCall{CallID: st.ch}}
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

// leftAtDoor records a call that leaves while an offer is heard.
func (c *Controller) leftAtDoor(st *call) {
	if st.offered != OfferNothing {
		st.offered = OfferNothing
		count(c.opt.DroppedAtDoor)
		c.log.Warn("ivr call left before a choice was made", "channel", st.ch)
	}
}

// count adds one to a metric that this process exports.
func count(m *metrics.Counter) {
	if m != nil {
		m.Add(1)
	}
}
