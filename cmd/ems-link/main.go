// Command ems-link is the laboratory side of the proposed link with the 912
// call and dispatch centre (ADR-0062). `demo` walks one synthetic incident
// through the contract. `sandbox` serves the contract on this computer, so that
// a partner's developer can build against it. It reads no Sauti database,
// contacts no other system, and refuses production.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/emshttp"
	"sautihealth.com/sauti/internal/platform/env"
	"sautihealth.com/sauti/internal/platform/logging"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := slog.New(logging.NewHandler(os.Stderr, slog.LevelInfo))
	if err := run(ctx, os.Args[1:], os.Stdout, log); err != nil {
		log.Error("ems-link stopped", "err", err)
		os.Exit(1)
	}
}

const usage = "usage: ems-link demo | ems-link sandbox [-addr 127.0.0.1:7870] [-dir var/ems-sandbox]"

func run(ctx context.Context, args []string, out io.Writer, log *slog.Logger) error {
	senv, err := env.Environment()
	if err != nil {
		return err
	}
	if senv == "production" {
		return errors.New("ems-link: production needs a signed data-sharing agreement, an agreed field map, the DPO's approval of the new records, and partner certificates; refusing to start")
	}
	if len(args) == 0 {
		return errors.New(usage)
	}
	data, err := os.ReadFile(filepath.Join(env.Default("SAUTI_CONFIG_DIR", "config"), "gated", "gazetteer.yaml"))
	if err != nil {
		return err
	}
	places, err := location.ParseFile(data)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("ems-link", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", "127.0.0.1:7870", "loopback address")
	dir := fs.String("dir", "var/ems-sandbox", "directory for the test certificates")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "demo":
		return demo(ctx, places, out, log)
	case "sandbox":
		return sandbox(ctx, places, *addr, *dir, out, log)
	}
	return errors.New(usage)
}

// lab is a running server on loopback with one certificate for each partner.
type lab struct {
	url                  string
	ca                   *emshttp.TestCA
	desk, facility, self emshttp.TestCert
	journal              *emslink.Journal
	served               chan error
	srv                  *http.Server
}

func start(ctx context.Context, places location.File, addr string, log *slog.Logger) (*lab, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return nil, errors.New("ems-link: the address must be 127.0.0.1 or [::1] with a port, for example 127.0.0.1:7870")
	}
	l := &lab{journal: &emslink.Journal{}, served: make(chan error, 1)}
	if l.ca, err = emshttp.NewTestCA(); err != nil {
		return nil, err
	}
	for name, c := range map[string]*emshttp.TestCert{"ems-912": &l.desk, "facility-module": &l.facility, "sauti": &l.self} {
		if *c, err = l.ca.Issue(name + " TEST"); err != nil {
			return nil, err
		}
	}
	api := &emshttp.Server{Feed: l.journal, Inbox: l.journal, Places: places, Log: log, Partners: map[string]emslink.Partner{
		emshttp.Pin(l.desk.TLS.Leaf): emslink.EMS912(), emshttp.Pin(l.facility.TLS.Leaf): emslink.Facility("facility-module", places.Facilities[0].ID)}}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	l.url = "https://" + ln.Addr().String() + "/ems/v1/messages"
	l.srv = &http.Server{Handler: api.Handler(), TLSConfig: emshttp.TLSConfig(l.self.TLS, l.ca.Pool()),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	go func() { l.served <- l.srv.ServeTLS(ln, "", "") }()
	return l, nil
}

func (l *lab) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.srv.Shutdown(ctx)
}

func envelope(t emslink.Type, ref incident.Reference, at time.Time) emslink.Message {
	return emslink.Message{ID: uuid.NewV7(), SchemaVersion: emslink.SchemaVersion, Type: t, Reference: ref, OccurredAt: at}
}

// sample is what Sauti sends about one synthetic incident that began at begin.
// Only the incident messages come from events. The others are made here,
// because nothing in Sauti leads to them yet.
func sample(places location.File, begin time.Time) ([]emslink.Message, error) {
	events, err := emslink.SampleEvents(places, incident.SevRed, begin)
	if err != nil {
		return nil, err
	}
	msgs, err := emslink.Builder{Share: []incident.Severity{incident.SevRed}, Places: places}.Messages(events)
	if err != nil {
		return nil, err
	}
	ref, rec := msgs[0].Reference, msgs[0].Incident
	request := envelope(emslink.AmbulanceRequested, ref, begin.Add(10*time.Minute))
	request.AmbulanceRequest = &emslink.AmbulanceRequest{RequestID: uuid.NewV7(), ReasonCode: emslink.PendingReasons[0], Location: rec.Location}
	handover := envelope(emslink.HandoverRecorded, ref, begin.Add(16*time.Minute))
	handover.Handover = &emslink.Handover{FacilityID: places.Facilities[0].ID, Severity: rec.Severity, Category: rec.Category, AgeBand: rec.AgeBand}
	second := envelope(emslink.AmbulanceRequested, ref, begin.Add(13*time.Minute))
	second.AmbulanceRequest = &emslink.AmbulanceRequest{RequestID: uuid.NewV7(), ReasonCode: emslink.PendingReasons[1], Location: rec.Location}
	withdrawn := envelope(emslink.AmbulanceWithdrawn, ref, begin.Add(14*time.Minute))
	withdrawn.Withdrawal = &emslink.Withdrawal{RequestID: second.AmbulanceRequest.RequestID}
	erasure := envelope(emslink.ErasureRequested, ref, begin.Add(41*time.Minute))
	erasure.Erasure = &emslink.Erasure{Reason: emslink.ErasureReasons[0]}
	msgs = append(msgs, request, second, withdrawn, handover, erasure)
	slices.SortStableFunc(msgs, func(a, b emslink.Message) int { return a.OccurredAt.Compare(b.OccurredAt) })
	return msgs, nil
}

// firstRequest is the ID of the first ambulance request in msgs.
func firstRequest(msgs []emslink.Message) uuid.UUID {
	i := slices.IndexFunc(msgs, func(m emslink.Message) bool { return m.AmbulanceRequest != nil })
	return msgs[i].AmbulanceRequest.RequestID
}

// writeOwn puts data in a file that only this user can read. It replaces a
// file that is there, because the old one may be readable by others.
func writeOwn(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// quoted makes a path one word for the shell.
func quoted(parts ...string) string {
	return "'" + strings.ReplaceAll(filepath.Join(parts...), "'", `'\''`) + "'"
}

func sandbox(ctx context.Context, places location.File, addr, dir string, out io.Writer, log *slog.Logger) error {
	msgs, err := sample(places, time.Now().Add(-45*time.Minute))
	if err != nil {
		return err
	}
	l, err := start(ctx, places, addr, log)
	if err != nil {
		return err
	}
	defer l.stop()
	if err := l.journal.Publish(msgs...); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"ca.pem": l.ca.PEM(), "ems-912.pem": l.desk.CertPEM, "ems-912-key.pem": l.desk.KeyPEM,
		"facility.pem": l.facility.CertPEM, "facility-key.pem": l.facility.KeyPEM} {
		if err := writeOwn(dir, name, data); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(out, "Synthetic data only. The test certificates in %s are valid for one day.\n\ncurl --cacert %s --cert %s --key %s %s\n",
		dir, quoted(dir, "ca.pem"), quoted(dir, "ems-912.pem"), quoted(dir, "ems-912-key.pem"), l.url)
	select {
	case <-ctx.Done():
		return nil
	case err := <-l.served:
		return err
	}
}

func demo(ctx context.Context, places location.File, out io.Writer, log *slog.Logger) error {
	begin := time.Now().Add(-45 * time.Minute)
	msgs, err := sample(places, begin)
	if err != nil {
		return err
	}
	l, err := start(ctx, places, "127.0.0.1:0", log)
	if err != nil {
		return err
	}
	defer l.stop()
	if err := l.journal.Publish(msgs...); err != nil {
		return err
	}
	ref, asked := msgs[0].Reference, firstRequest(msgs)
	seen := envelope(emslink.IncidentAcknowledged, ref, begin.Add(time.Minute))
	seen.Acknowledgement = &emslink.Acknowledgement{PartnerIncidentID: "TEST-0001"}
	eta := begin.Add(35 * time.Minute)
	sent := envelope(emslink.AmbulanceReported, ref, begin.Add(12*time.Minute))
	sent.Ambulance = &emslink.Ambulance{Status: "dispatched", RequestID: &asked, Unit: "TEST-AMB-1", ExpectedArrivalAt: &eta}
	taken := envelope(emslink.HandoverConfirmed, ref, begin.Add(31*time.Minute))
	taken.Confirmation = &emslink.Confirmation{FacilityID: places.Facilities[0].ID, ReceivingUnit: "maternity"}

	allow := []string{"127.0.0.1"}
	for _, step := range []struct {
		who  string
		cert emshttp.TestCert
		msgs []emslink.Message
	}{{"912", l.desk, []emslink.Message{seen, sent, sent}}, {"facility", l.facility, []emslink.Message{taken}}} {
		c, err := emshttp.NewClient(l.url, allow, &tls.Config{RootCAs: l.ca.Pool(), Certificates: []tls.Certificate{step.cert.TLS}, MinVersion: tls.VersionTLS13})
		if err != nil {
			return err
		}
		for _, m := range step.msgs {
			if err := c.Send(ctx, m); err != nil {
				return err
			}
		}
	}
	for _, side := range []struct {
		arrow string
		reads emslink.Scope
	}{{"Sauti -> 912     ", emslink.EMS912().Reads}, {"Sauti -> facility", emslink.Facility("", places.Facilities[0].ID).Reads}} {
		page, err := l.journal.After(ctx, side.reads, "", 100)
		if err != nil {
			return err
		}
		for _, m := range page.Messages {
			_, _ = fmt.Fprintf(out, "%s  %-26s %s\n", side.arrow, m.Type, detail(m))
		}
	}
	for _, m := range l.journal.Received() {
		_, _ = fmt.Fprintf(out, "partner -> Sauti   %-26s %s\n", m.Type, detail(m))
	}
	_, _ = fmt.Fprintln(out, "ems-link demo: synthetic data, no real system contacted; a repeated message was recorded once")
	return nil
}

func detail(m emslink.Message) string {
	switch {
	case m.Incident != nil:
		return fmt.Sprintf("status=%s severity=%s revision=%d", m.Incident.Status, m.Incident.Severity, m.Incident.Revision)
	case m.AmbulanceRequest != nil:
		return "reason=" + m.AmbulanceRequest.ReasonCode
	case m.Handover != nil:
		return "facility=" + m.Handover.FacilityID
	case m.Ambulance != nil:
		return fmt.Sprintf("status=%s unit=%s", m.Ambulance.Status, m.Ambulance.Unit)
	case m.Confirmation != nil:
		return "facility=" + m.Confirmation.FacilityID
	}
	return ""
}
