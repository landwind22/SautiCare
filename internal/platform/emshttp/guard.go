package emshttp

import (
	"log"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"sautihealth.com/sauti/internal/platform/metrics"
)

// Each partner has limits of its own, so a fault in one system cannot use up
// what another needs (NIST SP 800-228, REC-API-16). They leave ample room for
// a partner that reads every second and answers at once.
const (
	ratePerSecond = 10
	burst         = 60
	maxInFlight   = 8
)

// Metrics counts what the link does. No name or value holds incident data.
type Metrics struct {
	requests, refused, limited, failed, recorded, duplicates *metrics.Counter
	watched                                                  atomic.Pointer[guard]
}

// NewMetrics registers the link's metrics.
func NewMetrics(r *metrics.Registry) *Metrics {
	m := &Metrics{
		requests:   r.Counter("sauti_ems_requests_total", "Requests from partners of the 912 link."),
		refused:    r.Counter("sauti_ems_refused_total", "Partner requests refused with a 4xx status."),
		limited:    r.Counter("sauti_ems_rate_limited_total", "Partner requests refused by a limit."),
		failed:     r.Counter("sauti_ems_failed_total", "Partner requests that ended in a 5xx status."),
		recorded:   r.Counter("sauti_ems_messages_recorded_total", "Messages from partners that were recorded."),
		duplicates: r.Counter("sauti_ems_messages_duplicate_total", "Messages from partners that were recorded before."),
	}
	// Worked out at each scrape: a partner that is silent causes no request.
	r.GaugeFunc("sauti_ems_partner_silence_seconds", "Seconds since the quietest expected partner was last answered.", func() float64 {
		if g := m.watched.Load(); g != nil {
			return g.silence().Seconds()
		}
		return 0
	})
	return m
}

// guard limits each partner and remembers when it was last answered.
type guard struct {
	mu    sync.Mutex
	now   func() time.Time
	state map[string]*partnerState
}

type partnerState struct {
	tokens   float64
	at, seen time.Time
	met      bool // has been answered at least once
	inFlight int
}

func newGuard(now func() time.Time, ids []string) *guard {
	g := &guard{now: now, state: map[string]*partnerState{}}
	g.expect(ids)
	return g
}

func (g *guard) fresh() *partnerState {
	return &partnerState{tokens: burst, at: g.now(), seen: g.now()}
}

// expect sets who is on the partner list. Those who stay keep their limits and
// their last contact.
func (g *guard) expect(ids []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id := range g.state {
		if !slices.Contains(ids, id) {
			delete(g.state, id)
		}
	}
	for _, id := range ids {
		if g.state[id] == nil {
			g.state[id] = g.fresh()
		}
	}
}

// enter takes one token. When it reports false, wait is when to try again.
func (g *guard) enter(id string) (wait time.Duration, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	s := g.state[id]
	if s == nil { // taken off the list a moment ago
		return time.Second, false
	}
	s.tokens = min(burst, s.tokens+now.Sub(s.at).Seconds()*ratePerSecond)
	s.at = now
	if s.inFlight >= maxInFlight {
		return time.Second, false
	}
	if s.tokens < 1 {
		return time.Duration((1 - s.tokens) / ratePerSecond * float64(time.Second)), false
	}
	s.tokens--
	s.inFlight++
	return 0, true
}

func (g *guard) leave(id string, answered bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.state[id]
	if s == nil {
		return
	}
	s.inFlight = max(0, s.inFlight-1)
	if answered {
		s.seen, s.met = g.now(), true
	}
}

// contact is when a partner was last answered, if it ever was.
func (g *guard) contact(id string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.state[id]; s != nil && s.met {
		return s.seen, true
	}
	return time.Time{}, false
}

// silence is how long ago the quietest partner was last answered.
func (g *guard) silence() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	var longest time.Duration
	for _, s := range g.state {
		longest = max(longest, g.now().Sub(s.seen))
	}
	return longest
}

func retryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
}

// outcome is what one request did, for the log and the metrics.
type outcome struct {
	http.ResponseWriter
	status             int
	code, typ, message string
}

func (o *outcome) WriteHeader(status int) {
	o.status = status
	o.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the connection.
func (o *outcome) Unwrap() http.ResponseWriter { return o.ResponseWriter }

// note counts and logs one request. The log names the partner, the message and
// the result, and nothing about an incident.
func (s *Server) note(r *http.Request, partner string, o *outcome, took time.Duration) {
	level := slog.LevelInfo
	switch {
	case r.Method == http.MethodGet && o.status < 400:
		level = slog.LevelDebug // a partner reads every few seconds
	case o.status >= 500:
		level = slog.LevelError
	case o.status >= 400:
		level = slog.LevelWarn
	}
	method := r.Method
	if method != http.MethodGet && method != http.MethodPost {
		method = "other" // the caller may choose any word
	}
	s.Log.LogAttrs(r.Context(), level, "ems link request", slog.String("partner", partner), slog.String("method", method), slog.String("path", r.Pattern),
		slog.Int("status", o.status), slog.String("result", o.code), slog.String("type", o.typ), slog.String("message", o.message), slog.Duration("took", took))
	if s.Metrics == nil {
		return
	}
	s.Metrics.requests.Add(1)
	switch {
	case o.status == http.StatusTooManyRequests:
		s.Metrics.limited.Add(1)
	case o.status >= 500:
		s.Metrics.failed.Add(1)
	case o.status >= 400:
		s.Metrics.refused.Add(1)
	}
	switch o.code {
	case "recorded":
		s.Metrics.recorded.Add(1)
	case "duplicate":
		s.Metrics.duplicates.Add(1)
	}
}

// ConnectionLog is for http.Server.ErrorLog. A stranger chooses part of what the
// standard library writes there, so the text is dropped and only the fact is
// logged, at most once a second.
func ConnectionLog(l *slog.Logger) *log.Logger { return log.New(&connectionLog{to: l}, "", 0) }

type connectionLog struct {
	to   *slog.Logger
	mu   sync.Mutex
	last time.Time
	n    int
}

func (c *connectionLog) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	if now := time.Now(); now.Sub(c.last) >= time.Second {
		c.to.Warn("ems link connections failed before a request", "count", c.n)
		c.last, c.n = now, 0
	}
	return len(b), nil
}
