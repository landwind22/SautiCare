package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/emshttp"
)

// demo plays two emergencies of two hours ago in one go: 912 answers the first,
// a facility takes over its patient, and at the end Sauti asks for the erasure.
func demo(ctx context.Context, places location.File, out io.Writer, log *slog.Logger) error {
	c, err := newCerts()
	if err != nil {
		return err
	}
	l, err := start(ctx, practice(places, "127.0.0.1:0", c, log))
	if err != nil {
		return err
	}
	defer l.stop()
	begin := time.Now().Add(-2 * time.Hour)
	p := &player{places: places, journal: l.journal, pace: 1}
	if err := errors.Join(p.begin(begin), p.begin(begin.Add(time.Minute)), p.publish(begin.Add(11*time.Minute))); err != nil {
		return err
	}
	read := func(who emslink.Partner) ([]emslink.Message, error) {
		page, err := l.journal.After(ctx, who.Reads, "", 100)
		return page.Messages, err
	}
	send := func(cert emshttp.TestCert, m emslink.Message) error {
		cl, err := emshttp.NewClient(l.url, []string{"127.0.0.1"}, c.client(cert), emshttp.Pin(c.sauti.TLS.Leaf))
		if err != nil {
			return err
		}
		return cl.Send(ctx, m)
	}
	ems, facility := emslink.EMS912(), emslink.Facility("facility-module", places.Facilities[0].ID, places.Facilities[len(places.Facilities)-1].ID)
	seen, err := read(ems)
	if err != nil {
		return err
	}
	ref := seen[0].Reference
	i := slices.IndexFunc(seen, func(m emslink.Message) bool { return m.AmbulanceRequest != nil && m.Reference == ref })
	asked, eta := seen[i].AmbulanceRequest.RequestID, begin.Add(35*time.Minute)

	ack := envelope(emslink.IncidentAcknowledged, ref, begin.Add(time.Minute))
	ack.Acknowledgement = &emslink.Acknowledgement{PartnerIncidentID: "TEST-0001"}
	yes := envelope(emslink.AmbulanceReported, ref, begin.Add(11*time.Minute))
	yes.Ambulance = &emslink.Ambulance{Status: "accepted", RequestID: &asked}
	unit := envelope(emslink.AmbulanceReported, ref, begin.Add(12*time.Minute))
	unit.Ambulance = &emslink.Ambulance{Status: "dispatched", RequestID: &asked, Unit: "TEST-AMB-1", ExpectedArrivalAt: &eta}
	if err := errors.Join(send(c.desk, ack), send(c.desk, yes), send(c.desk, unit), send(c.desk, unit), p.publish(begin.Add(30*time.Minute))); err != nil {
		return err
	}
	coming, err := read(facility)
	if err != nil {
		return err
	}
	i = slices.IndexFunc(coming, func(m emslink.Message) bool { return m.Handover != nil && m.Reference == ref })
	taken := envelope(emslink.HandoverConfirmed, ref, begin.Add(31*time.Minute))
	taken.Confirmation = &emslink.Confirmation{HandoverID: coming[i].ID, FacilityID: places.Facilities[0].ID, ReceivingUnit: "maternity"}
	if err := errors.Join(send(c.facility, taken), p.publish(begin.Add(48*time.Minute))); err != nil {
		return err
	}
	show := func(side string, ms []emslink.Message) {
		for _, m := range ms {
			_, _ = fmt.Fprintf(out, "%s  %s  %-27s %s\n", side, m.Reference.Spoken(), m.Type, detail(m))
		}
	}
	toEMS, err1 := read(ems)
	toFacility, err2 := read(facility)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	show("Sauti -> 912     ", toEMS)
	show("Sauti -> facility", toFacility)
	show("partner -> Sauti ", l.journal.Received())
	if err := p.publish(time.Now()); err != nil {
		return err
	}
	left, err := read(ems)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "\nLater, all that 912 can still read:")
	show("Sauti -> 912     ", left)
	_, _ = fmt.Fprintln(out, "\nSynthetic data. No real system was contacted. A repeated message was recorded once.")
	return nil
}

func detail(m emslink.Message) string {
	switch {
	case m.Incident != nil && m.Incident.MergedInto != nil:
		return "status=merged into " + m.Incident.MergedInto.Spoken()
	case m.Incident != nil:
		return "status=" + string(m.Incident.Status)
	case m.AmbulanceRequest != nil:
		return "reason=" + m.AmbulanceRequest.ReasonCode
	case m.Handover != nil:
		return "facility=" + m.Handover.FacilityID
	case m.NoHandover != nil:
		return "facility=" + m.NoHandover.FacilityID
	case m.Erasure != nil:
		return "reason=" + m.Erasure.Reason
	case m.Ambulance != nil && m.Ambulance.Unit != "":
		return "status=" + m.Ambulance.Status + " unit=" + m.Ambulance.Unit
	case m.Ambulance != nil:
		return "status=" + m.Ambulance.Status
	case m.Confirmation != nil:
		return "facility=" + m.Confirmation.FacilityID
	}
	return ""
}
