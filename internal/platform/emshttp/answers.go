package emshttp

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/platform/egress"
)

// Answers is what ems-link gives the console on the same computer (ADR-0064):
// each shared incident with 912's messages, and what is needed to judge them.
// Nothing of it is stored.
type Answers struct {
	// KeptSince is when ems-link started. Earlier answers are gone.
	KeptSince  time.Time `json:"kept_since"`
	FeedReadAt time.Time `json:"feed_read_at"`
	// LastContact is when 912 last read, answered or took a message.
	LastContact *time.Time       `json:"last_contact,omitzero"`
	Withheld    int              `json:"withheld"`
	Incidents   []emslink.Thread `json:"incidents"`
	// MoreIncidents counts the open incidents that Incidents leaves out.
	MoreIncidents int `json:"more_incidents,omitzero"`
}

const (
	answersTimeout = 2 * time.Second
	// answersFor is how long one reading serves every open console.
	answersFor = 2 * time.Second
	// answersBytes protects this process. The largest reply that
	// emslink.Journal.Threads can give is below it.
	answersBytes = 8 << 20
)

// AnswersReader reads Answers for console-api. When ems-link does not answer it
// gives the last reading together with the error.
type AnswersReader struct {
	url  string
	http *http.Client

	mu    sync.Mutex
	last  Answers
	tried time.Time
	read  time.Time
	err   error
}

// NewAnswersReader takes the address of ems-link's /answers. It must be on this
// computer: the answers are about incidents, and the way there is not encrypted.
func NewAnswersReader(address string) (*AnswersReader, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" {
		return nil, errors.New("emshttp: the address of 912's answers must be a plain http URL")
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		return nil, errors.New("emshttp: the address of 912's answers must be a loopback IP")
	}
	return &AnswersReader{url: u.String(), http: egress.NewClient([]string{u.Hostname()}, answersTimeout)}, nil
}

// Answers gives the latest reading and when it was made.
func (a *AnswersReader) Answers(ctx context.Context) (Answers, time.Time, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if time.Since(a.tried) < answersFor {
		return a.last, a.read, a.err
	}
	got, err := a.fetch(ctx)
	if ctx.Err() != nil {
		return a.last, a.read, ctx.Err() // one console that went away says nothing about 912
	}
	a.tried, a.err = time.Now(), err
	if err == nil {
		a.last, a.read = got, a.tried
	}
	return a.last, a.read, a.err
}

func (a *AnswersReader) fetch(ctx context.Context) (Answers, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return Answers{}, err
	}
	res, err := a.http.Do(req)
	if err != nil {
		return Answers{}, fmt.Errorf("emshttp: reading 912's answers: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return Answers{}, fmt.Errorf("emshttp: reading 912's answers: status %d", res.StatusCode)
	}
	var out Answers
	if err := json.UnmarshalRead(io.LimitReader(res.Body, answersBytes), &out); err != nil {
		return Answers{}, fmt.Errorf("emshttp: 912's answers are not readable, or longer than %d MiB", answersBytes>>20)
	}
	if out.KeptSince.IsZero() {
		return Answers{}, errors.New("emshttp: 912's answers do not say since when they are kept")
	}
	for _, x := range out.Incidents {
		for _, m := range x.Answers {
			if err := m.Validate(); err != nil {
				return Answers{}, fmt.Errorf("emshttp: one of 912's answers: %w", err)
			}
		}
	}
	return out, nil
}
