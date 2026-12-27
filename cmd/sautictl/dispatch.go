package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// setDispatch suspends or resumes dispatch. It says when nothing changed, and
// whose decision stands: this one is then in no register (F-50).
func setDispatch(ctx context.Context, store *opstore.Store, suspend bool, reason string, staff uuid.UUID, yes bool, out io.Writer) error {
	word, effect := "resume", "Resuming dispatch alerts responders about every open incident at once."
	if suspend {
		word = "suspend"
		effect = "Suspending dispatch stops every new alert to responders. Callers hear that a coordinator will call them back, so somebody must."
	}
	was, err := store.DispatchControl(ctx)
	if err != nil {
		return err
	}
	if was.Suspended != suspend {
		if err := confirm(yes, word, "Dispatch is "+standing(was)+".\n"+effect); err != nil {
			return err
		}
		changed, err := store.DecideDispatch(ctx, suspend, reason, staff, was)
		if err != nil {
			return err
		}
		if changed {
			fmt.Fprintf(out, "dispatch is now %s: %s, by %s\n", stateName(suspend), reason, staff)
			return nil
		}
		if was, err = store.DispatchControl(ctx); err != nil {
			return err
		}
		if was.Suspended != suspend {
			return fmt.Errorf("another decision came first: dispatch is %s. Nothing changed. If yours still applies, run the command again", standing(was))
		}
	}
	fmt.Fprintf(out, "dispatch was already %s. Nothing changed, and this decision is not in the register.\n", standing(was))
	return nil
}

func stateName(suspended bool) string {
	if suspended {
		return "suspended"
	}
	return "active"
}

func standing(c dispatch.Control) string {
	return fmt.Sprintf("%s since %s (%s, by %s)", stateName(c.Suspended), c.At.Format(time.RFC3339), c.Reason, decidedBy(c.StaffID))
}

func decidedBy(staff *uuid.UUID) string {
	if staff == nil {
		return "automatic"
	}
	return staff.String()
}

type statusReport struct {
	Suspended bool          `json:"suspended"`
	Surge     bool          `json:"surge"`
	Waiting   int           `json:"waiting"`
	Free      int           `json:"free_responders"`
	Register  []registerRow `json:"register"`
}

type registerRow struct {
	At       time.Time `json:"at"`
	Action   string    `json:"action"`
	Reason   string    `json:"reason"`
	By       string    `json:"by"`
	Failures int       `json:"failures,omitempty"`
	Window   int       `json:"window,omitempty"`
}

// dispatchStatus prints whether dispatch is suspended, the surge counts
// (Build Prompt §10.4: calls waiting for a first acceptance against responders
// free now) and the last ten rows of the dated register.
func dispatchStatus(ctx context.Context, store *opstore.Store, asJSON bool, out io.Writer) error {
	on, err := store.DispatchSuspended(ctx)
	if err != nil {
		return err
	}
	sg, err := store.DispatchSurge(ctx)
	if err != nil {
		return err
	}
	log, err := store.ControlLog(ctx, 10)
	if err != nil {
		return err
	}
	if asJSON {
		r := statusReport{Suspended: on, Surge: sg.Surge, Waiting: sg.Waiting, Free: sg.Available, Register: []registerRow{}}
		for _, e := range log {
			r.Register = append(r.Register, registerRow{At: e.At, Action: e.Action, Reason: e.Reason, By: decidedBy(e.StaffID), Failures: e.Failures, Window: e.Window})
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	state, surge := "active", "no"
	if on {
		state = "SUSPENDED"
	}
	if sg.Surge {
		surge = "YES"
	}
	fmt.Fprintf(out, "dispatch: %s\nsurge: %s (%d waiting, %d free responders)\n", state, surge, sg.Waiting, sg.Available)
	for _, e := range log {
		fmt.Fprintf(out, "%s  %s %s  by %s", e.At.Format(time.RFC3339), e.Action, e.Reason, decidedBy(e.StaffID))
		if e.Action == "stopping_rule_breached" {
			fmt.Fprintf(out, "  (%d of %d red incidents failed)", e.Failures, e.Window)
		}
		fmt.Fprintln(out)
	}
	return nil
}
