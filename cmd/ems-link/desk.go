package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/egress"
	"sautihealth.com/sauti/internal/platform/metrics"
)

//go:embed desk
var deskFiles embed.FS

// desk plays the 912 desk. It is an ordinary partner: it knows only what the
// contract gives it, over the same certificates.
type desk struct {
	url    string
	client *http.Client
	player *player

	polling sync.Mutex // held for a whole read of the feed

	mu     sync.Mutex
	cursor string
	got    []emslink.Message
	sent   []emslink.Message
	asOf   time.Time // when the feed last answered
	cut    bool      // staff practise a lost link
	erased map[incident.Reference]bool
	// unsure holds answers that Sauti did not confirm. The same decision again
	// is the same message, so it cannot count twice.
	unsure map[string]emslink.Message
}

// deskState is what the page shows.
type deskState struct {
	Now      time.Time         `json:"now"`
	AsOf     time.Time         `json:"as_of"`
	Cut      bool              `json:"cut"`
	Messages []emslink.Message `json:"messages"`
	Sent     []emslink.Message `json:"sent"`
}

func (d *desk) state() deskState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return deskState{Now: time.Now().UTC(), AsOf: d.asOf, Cut: d.cut, Messages: append([]emslink.Message{}, d.got...), Sent: append([]emslink.Message{}, d.sent...)}
}

var errLink = errors.New("no answer from Sauti")

func (d *desk) call(ctx context.Context, method, query string, body []byte, into any) (int, error) {
	d.mu.Lock()
	cut := d.cut
	d.mu.Unlock()
	if cut {
		return 0, errLink
	}
	req, err := http.NewRequestWithContext(ctx, method, d.url+query, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := d.client.Do(req)
	if err != nil {
		return 0, errLink
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return 0, errLink
	}
	return res.StatusCode, json.Unmarshal(data, into)
}

// poll reads the feed until it is empty.
func (d *desk) poll(ctx context.Context) {
	d.polling.Lock()
	defer d.polling.Unlock()
	for {
		d.mu.Lock()
		query := "?after=" + d.cursor
		d.mu.Unlock()
		var page emslink.Page
		if status, err := d.call(ctx, http.MethodGet, query, nil, &page); err != nil || status != http.StatusOK {
			return
		}
		d.mu.Lock()
		d.cursor, d.asOf = page.Next, page.AsOf
		for _, m := range page.Messages {
			if m.Type == emslink.ErasureRequested {
				about := func(o emslink.Message) bool { return o.Reference == m.Reference }
				d.got, d.sent = slices.DeleteFunc(d.got, about), slices.DeleteFunc(d.sent, about)
				maps.DeleteFunc(d.unsure, func(_ string, o emslink.Message) bool { return about(o) })
				if d.erased == nil {
					d.erased = map[incident.Reference]bool{}
				}
				d.erased[m.Reference] = true
				continue
			}
			d.got = append(d.got, m)
		}
		d.mu.Unlock()
		if len(page.Messages) == 0 {
			return
		}
	}
}

// decision is what a person at the desk pressed.
type decision struct {
	Kind      string             `json:"kind"` // seen, accept, decline or unit
	Reference incident.Reference `json:"reference"`
	RequestID *uuid.UUID         `json:"request_id,omitzero"`
	Unit      string             `json:"unit,omitempty"`
	Status    string             `json:"status,omitempty"`
	Minutes   int                `json:"minutes,omitempty"`
}

func (c decision) message(now time.Time) (emslink.Message, error) {
	m := envelope(emslink.AmbulanceReported, c.Reference, now)
	switch c.Kind {
	case "seen":
		m.Type, m.Acknowledgement = emslink.IncidentAcknowledged, &emslink.Acknowledgement{}
	case "accept", "decline":
		m.Ambulance = &emslink.Ambulance{Status: map[string]string{"accept": "accepted", "decline": "declined"}[c.Kind], RequestID: c.RequestID}
	case "unit":
		m.Ambulance = &emslink.Ambulance{Status: c.Status, RequestID: c.RequestID, Unit: c.Unit}
		if c.Minutes > 0 && c.Minutes <= 240 {
			eta := now.Add(time.Duration(c.Minutes) * time.Minute)
			m.Ambulance.ExpectedArrivalAt = &eta
		}
	default:
		return m, errors.New("unknown decision")
	}
	return m, m.Validate()
}

// key tells two decisions apart.
func (c decision) key() string {
	request := ""
	if c.RequestID != nil {
		request = c.RequestID.String()
	}
	return strings.Join([]string{c.Kind, string(c.Reference), request, c.Unit, c.Status}, " ")
}

const unconfirmed = "Sauti did not confirm this answer. It may have arrived. Press again, or telephone Sauti."

type reply struct {
	OK      bool   `json:"ok"`
	Request string `json:"request,omitempty"`
	Problem string `json:"problem,omitempty"`
}

func (d *desk) decide(ctx context.Context, c decision) reply {
	d.mu.Lock()
	m, again := d.unsure[c.key()]
	d.mu.Unlock()
	if !again {
		var err error
		if m, err = c.message(time.Now()); err != nil {
			return reply{Problem: "This answer cannot be sent."}
		}
	}
	data, err := emslink.Encode(m)
	if err != nil {
		return reply{Problem: "This answer cannot be sent."}
	}
	var res struct {
		Request string `json:"request"`
		Code    string `json:"code"`
	}
	status, err := d.call(ctx, http.MethodPost, "", data, &res)
	switch {
	case err != nil || status >= http.StatusInternalServerError:
		d.mu.Lock()
		if d.unsure == nil {
			d.unsure = map[string]emslink.Message{}
		}
		if !d.erased[m.Reference] {
			d.unsure[c.key()] = m
		}
		d.mu.Unlock()
		return reply{Problem: unconfirmed}
	case status != http.StatusCreated && status != http.StatusOK:
		return reply{Problem: "Sauti refused the answer (" + res.Code + "). Telephone Sauti."}
	}
	d.mu.Lock()
	delete(d.unsure, c.key())
	if !d.erased[m.Reference] { // Sauti may have asked for the erasure meanwhile
		d.sent = append(d.sent, m)
	}
	d.mu.Unlock()
	return reply{OK: true, Request: res.Request}
}

// handler serves the page to this computer only. A page from elsewhere cannot
// use it: the host and the origin must be its own.
func (d *desk) handler(host string, log *slog.Logger) (http.Handler, error) {
	files, err := fs.Sub(deskFiles, "desk")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, v); err != nil {
			log.Error("the practice desk could not answer", "err", err)
		}
	}
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, _ *http.Request) { answer(w, d.state()) })
	post := func(path string, do func(ctx context.Context, body []byte) reply) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
			if err != nil || r.Header.Get("Content-Type") != "application/json" {
				http.Error(w, "send a small JSON object", http.StatusBadRequest)
				return
			}
			answer(w, do(r.Context(), body))
		})
	}
	post("/api/decide", func(ctx context.Context, body []byte) reply {
		var c decision
		if err := json.Unmarshal(body, &c, json.RejectUnknownMembers(true)); err != nil {
			return reply{Problem: "This answer cannot be sent."}
		}
		return d.decide(ctx, c)
	})
	post("/api/practise", func(ctx context.Context, _ []byte) reply {
		if d.player.full() {
			return reply{Problem: "This desk has had enough emergencies. Start it again."}
		}
		if err := d.player.begin(time.Now()); err != nil {
			return reply{Problem: "No new emergency could be made."}
		}
		d.poll(ctx)
		return reply{OK: true}
	})
	post("/api/link", func(_ context.Context, body []byte) reply {
		var c struct {
			Cut bool `json:"cut"`
		}
		if err := json.Unmarshal(body, &c); err != nil {
			return reply{Problem: "Unknown setting."}
		}
		d.mu.Lock()
		d.cut = c.Cut
		d.mu.Unlock()
		return reply{OK: true}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if origin := r.Header.Get("Origin"); r.Host != host || (origin != "" && origin != "http://"+host) {
			http.Error(w, "open this page at http://"+host, http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func deskPage(ctx context.Context, places location.File, addr string, pace float64, every time.Duration, out io.Writer, log *slog.Logger) error {
	if err := loopback(addr); err != nil {
		return err
	}
	c, err := newCerts()
	if err != nil {
		return err
	}
	l, err := start(ctx, places, "127.0.0.1:0", c, &emslink.Journal{}, metrics.NewRegistry(), log)
	if err != nil {
		return err
	}
	defer l.stop()
	d := &desk{url: l.url, player: &player{places: places, journal: l.journal, pace: pace},
		client: egress.NewClientWithTransport([]string{"127.0.0.1"}, 5*time.Second, &http.Transport{TLSClientConfig: c.client(c.desk)})}
	if err := d.player.begin(time.Now()); err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	h, err := d.handler(ln.Addr().String(), log)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()
	go d.player.run(ctx, every, log)
	_, _ = fmt.Fprintf(out, "Practice desk with synthetic data, %gx faster than in life: http://%s\n", pace, ln.Addr())
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		d.poll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			return err
		case <-tick.C:
		}
	}
}
