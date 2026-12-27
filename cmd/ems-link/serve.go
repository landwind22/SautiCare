package main

import (
	"context"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/emsfeed"
	"sautihealth.com/sauti/internal/platform/emshttp"
	"sautihealth.com/sauti/internal/platform/env"
	"sautihealth.com/sauti/internal/platform/health"
	"sautihealth.com/sauti/internal/platform/metrics"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// target is a partner's own address.
type target struct{ url, ca, pin string }

// serveConfig is what the operator chooses.
type serveConfig struct {
	addr, admin string
	// dir holds the certificates. It is not the sandbox's: a certificate that was
	// given out for made-up incidents must not open real ones.
	dir string
	// facilities are named one by one. Without any, the facility system reads nothing.
	facilities []string
	to         target
}

const (
	syncEvery = time.Second
	// placesEvery is how often a new gazetteer version is looked for.
	placesEvery = 5 * time.Second
	// staleAfter is when the feed counts as stopped. The contract tells partners
	// a minute; Sauti wants to know before them.
	staleAfter = 30 * time.Second
)

// serve is Option B on a development or test system: the contract, fed from the
// event log. It logs in as op_readonly, so it cannot change an incident. What a
// partner sends stays in memory, because ambulance status is a new kind of
// record that the DPO must approve first.
func serve(ctx context.Context, c serveConfig, out io.Writer, log *slog.Logger) error {
	if err := errors.Join(loopback(c.addr), loopback(c.admin)); err != nil {
		return err
	}
	dsn, err := env.Required("SAUTI_OP_READONLY_DSN")
	if err != nil {
		return err
	}
	pool, err := pg.Connect(ctx, dsn, "ems-link", 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := opstore.New(pool)
	first, err := store.Snapshot(ctx)
	if err != nil {
		return err
	}
	for _, id := range c.facilities {
		if !slices.ContainsFunc(first.Facilities, func(f location.Facility) bool { return f.ID == id }) {
			return fmt.Errorf("ems-link: -facilities: %q is not in the gazetteer in force", id)
		}
	}
	var places atomic.Pointer[location.File]
	places.Store(&first)
	certs, err := keptCerts(c.dir)
	if err != nil {
		return err
	}
	j := &emslink.Journal{}
	feed := &emsfeed.Publisher{Store: store, Journal: j, Share: incident.SharedWith912, Log: log}
	j.ReadAt, j.Withheld = feed.ReadAt, feed.Withheld
	if err := feed.Sync(ctx); err != nil {
		return err
	}
	reg := metrics.NewRegistry()
	reg.GaugeFunc("sauti_ems_feed_age_seconds", "Seconds since the 912 feed last read the operational store.", func() float64 { return time.Since(feed.ReadAt()).Seconds() })
	reg.GaugeFunc("sauti_ems_withheld_incidents", "Incidents whose latest state could not be shared with 912.", func() float64 { return float64(feed.Withheld()) })
	var push *emslink.Delivery
	var waiting, taken atomic.Int64 // taken is when 912's own address last took a message
	if c.to.url != "" {
		if push, err = pushTo(c.to, certs, j, &taken, log); err != nil {
			return err
		}
		reg.GaugeFunc("sauti_ems_waiting_messages", "Messages that the partner's own address has not taken yet.", func() float64 { return float64(waiting.Load()) })
	}
	l, err := start(ctx, labConfig{addr: c.addr, certs: certs, places: func() location.File { return *places.Load() }, facilities: c.facilities, journal: j, metrics: reg, log: log})
	if err != nil {
		return err
	}
	defer l.stop()
	if err := certs.write(c.dir); err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", c.admin)
	if err != nil {
		return err
	}
	j.Since = time.Now().UTC()
	answers := func() emshttp.Answers {
		a := emshttp.Answers{KeptSince: j.Since, FeedReadAt: feed.ReadAt().UTC(), Withheld: feed.Withheld()}
		a.Incidents, a.MoreIncidents = j.Threads()
		at, ok := l.api.LastContact(emslink.EMS912().ID)
		if ns := taken.Load(); ns > 0 && time.Unix(0, ns).After(at) {
			at, ok = time.Unix(0, ns), true
		}
		if at = at.UTC(); ok {
			a.LastContact = &at
		}
		return a
	}
	srv := &http.Server{Handler: adminHandler(ln.Addr().String(), feed, reg, answers), ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 10 * time.Second}
	go func() { l.served <- srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	go feed.Run(ctx, syncEvery)
	if push != nil {
		go deliver(ctx, push, &waiting, log)
	}
	_, _ = fmt.Fprintf(out, "Serving red incidents of this development system at %s\nHealth, counters and 912's answers: http://%s\n\ncurl --cacert %s --cert %s --key %s %s\n",
		l.url, ln.Addr(), quoted(c.dir, "ca.pem"), quoted(c.dir, "ems-912.pem"), quoted(c.dir, "ems-912-key.pem"), l.url)
	fresh := time.NewTicker(placesEvery)
	defer fresh.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-l.served:
			return err
		case <-fresh.C:
			if f, err := store.Snapshot(ctx); err == nil {
				places.Store(&f)
			} else if ctx.Err() == nil {
				log.Error("the gazetteer could not be read again", "err", err)
			}
		}
	}
}

// adminHandler is for this computer: health, counters, and what 912 has
// answered, which console-api reads for the coordinators (ADR-0064).
func adminHandler(host string, feed *emsfeed.Publisher, reg *metrics.Registry, answers func() emshttp.Answers) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /livez", health.Handler(map[string]health.Check{}, nil))
	mux.Handle("GET /readyz", health.Handler(nil, map[string]health.Check{"feed": func(context.Context) error {
		if age := time.Since(feed.ReadAt()); age > staleAfter {
			return fmt.Errorf("the store was last read %s ago", age.Round(time.Second))
		}
		return nil
	}}))
	mux.Handle("GET /metrics", reg.Handler())
	mux.HandleFunc("GET /answers", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.MarshalWrite(w, answers())
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host { // a page elsewhere must not read it through a browser
			http.Error(w, "open this at http://"+host, http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// pushTo prepares sending to a partner's own address, on this computer only.
func pushTo(to target, c *certs, j *emslink.Journal, taken *atomic.Int64, log *slog.Logger) (*emslink.Delivery, error) {
	u, err := url.Parse(to.url)
	if err != nil || loopback(u.Host) != nil {
		return nil, errors.New("ems-link: -to must be an https address on 127.0.0.1 or [::1]")
	}
	ca, err := os.ReadFile(to.ca)
	if err != nil {
		return nil, fmt.Errorf("ems-link: -to-ca: %w", err)
	}
	conf := c.client(c.sauti)
	conf.RootCAs = x509.NewCertPool()
	if !conf.RootCAs.AppendCertsFromPEM(ca) {
		return nil, errors.New("ems-link: -to-ca holds no certificate")
	}
	client, err := emshttp.NewClient(to.url, []string{u.Hostname()}, conf, to.pin)
	if err != nil {
		return nil, err
	}
	client.Out = j.PushingTo912
	return &emslink.Delivery{Feed: j, Scope: emslink.EMS912().Reads, To: noting{client, j, taken}, Refused: func(m emslink.Message, err error) {
		log.Error("912 refused a message; a person must look at it", "type", m.Type, "message", m.ID, "err", err)
	}}, nil
}

// noting remembers how each message went, and when the partner last took one.
type noting struct {
	emslink.Sender
	journal *emslink.Journal
	at      *atomic.Int64
}

func (n noting) Send(ctx context.Context, m emslink.Message) error {
	err := n.Sender.Send(ctx, m)
	n.journal.PushedTo912(m.ID, err)
	if err == nil {
		n.at.Store(time.Now().UnixNano())
	}
	return err
}

func deliver(ctx context.Context, d *emslink.Delivery, waiting *atomic.Int64, log *slog.Logger) {
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for ctx.Err() == nil {
		err := d.Round(ctx)
		n, since := d.Waiting()
		waiting.Store(int64(n))
		if err != nil && ctx.Err() == nil {
			log.Warn("messages for 912 are waiting", "count", n, "since", since, "err", err)
		}
		select {
		case <-ctx.Done():
		case <-t.C:
		}
	}
}
