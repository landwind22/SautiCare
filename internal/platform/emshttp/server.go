// Package emshttp carries the internal/emslink messages over HTTPS with mutual
// certificates (ADR-0062, api/ems/v1/openapi.yaml). A partner that has no
// interface of its own reads and writes through the server. A partner that has
// one can also be sent the same messages by the client.
package emshttp

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/location"
)

const (
	maxBody      = 16 << 10
	defaultLimit = 50
	maxLimit     = 200
)

// Pin identifies a certificate by the SHA-256 of its public key. Taking a pin
// off the list ends that partner's access at once.
func Pin(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// Server is Sauti's side of the contract.
type Server struct {
	Feed    emslink.Feed
	Inbox   emslink.Inbox
	Places  func() location.File // the gazetteer in force
	Log     *slog.Logger
	Metrics *Metrics // optional
	// Read hears which partner asked for what follows after, and is given all up
	// to next. Optional.
	Read func(partner, after, next string)

	partners atomic.Pointer[map[string]emslink.Partner] // by Pin
	changing sync.Mutex
	once     sync.Once
	guard    *guard
}

func (s *Server) guarded() *guard {
	s.once.Do(func() { s.guard = newGuard(time.Now, nil) })
	return s.guard
}

// SetPartners replaces the list of who may call, by Pin. A partner that is no
// longer on it is refused from its next request, also on an open connection.
func (s *Server) SetPartners(byPin map[string]emslink.Partner) {
	list := maps.Clone(byPin)
	var ids []string
	for _, p := range list {
		ids = append(ids, p.ID)
	}
	s.changing.Lock() // or two changes at once could leave the two lists apart
	defer s.changing.Unlock()
	s.guarded().expect(ids)
	s.partners.Store(&list)
}

// TLSConfig accepts only clients whose certificate ca signed, on TLS 1.3.
func TLSConfig(cert tls.Certificate, ca *x509.CertPool) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: ca, ClientAuth: tls.RequireAndVerifyClientCert}
}

// Handler serves the contract's paths to the partners that SetPartners names.
func (s *Server) Handler() http.Handler {
	if s.Metrics != nil {
		s.Metrics.watched.Store(s.guarded())
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ems/v1/messages", s.withPartner(s.read))
	mux.HandleFunc("POST /ems/v1/messages", s.withPartner(s.receive))
	mux.HandleFunc("GET /ems/v1/reference-data", s.withPartner(s.reference))
	mux.HandleFunc("/", s.withPartner(func(w http.ResponseWriter, _ *http.Request, _ emslink.Partner) {
		problem(w, http.StatusNotFound, "unknown_path", "the contract has GET and POST /ems/v1/messages, and GET /ems/v1/reference-data")
	}))
	return mux
}

func (s *Server) withPartner(next func(http.ResponseWriter, *http.Request, emslink.Partner)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w, partner, begin := &outcome{ResponseWriter: rw, status: http.StatusOK}, "unknown", time.Now()
		defer func() { s.note(r, partner, w, time.Since(begin)) }()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			problem(w, http.StatusUnauthorized, "certificate_required", "a client certificate is required")
			return
		}
		cert := r.TLS.PeerCertificates[0]
		if time.Now().After(cert.NotAfter) { // the handshake may have been long ago
			problem(w, http.StatusUnauthorized, "certificate_required", "the client certificate has expired")
			return
		}
		var p emslink.Partner
		ok := false
		if list := s.partners.Load(); list != nil {
			p, ok = (*list)[Pin(cert)]
		}
		if !ok {
			problem(w, http.StatusForbidden, "unknown_partner", "this certificate is not on the partner list")
			return
		}
		partner = p.ID
		wait, ok := s.guarded().enter(p.ID)
		if !ok {
			retryAfter(w, wait)
			problem(w, http.StatusTooManyRequests, "rate_limited", "too many requests at once; wait as Retry-After says, then send the same request again")
			return
		}
		defer func() { s.guarded().leave(p.ID, w.status < 500) }()
		next(w, r, p)
	}
}

// Silence is how long ago the quietest partner was last answered. A link that
// is broken looks the same as one with nothing to say, so somebody must watch it.
func (s *Server) Silence() time.Duration { return s.guarded().silence() }

// LastContact is when a partner was last answered, if it ever was.
func (s *Server) LastContact(id string) (time.Time, bool) { return s.guarded().contact(id) }

func (s *Server) read(w http.ResponseWriter, r *http.Request, p emslink.Partner) {
	limit := defaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxLimit {
			problem(w, http.StatusBadRequest, "invalid_limit", "limit is a number from 1 to "+strconv.Itoa(maxLimit))
			return
		}
		limit = n
	}
	after := r.URL.Query().Get("after")
	page, err := s.Feed.After(r.Context(), p.Reads, after, limit)
	if errors.Is(err, emslink.ErrCursor) {
		problem(w, http.StatusBadRequest, "invalid_cursor", "after is not a next value of this feed; read again from the beginning, without after")
		return
	}
	if err != nil {
		s.fail(w, r, p, err)
		return
	}
	if s.Read != nil {
		next := page.Next
		if r.Method == http.MethodHead { // its answer carries no messages
			next = after
		}
		s.Read(p.ID, after, next)
	}
	write(w, http.StatusOK, "application/json", page)
}

type result struct {
	MessageID string `json:"message_id"`
	Result    string `json:"result"`
	Request   string `json:"request,omitempty"`
}

func (s *Server) receive(w http.ResponseWriter, r *http.Request, p emslink.Partner) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		problem(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "send application/json")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			problem(w, http.StatusRequestEntityTooLarge, "too_large", "a message is at most 16 KiB")
			return
		}
		problem(w, http.StatusBadRequest, "unreadable", "the request body could not be read")
		return
	}
	// Permission comes before the checks, whose answers say more.
	if t, known := emslink.TypeOf(data); known && !slices.Contains(p.Sends, t) {
		problem(w, http.StatusForbidden, "type_not_allowed", "this partner does not send "+string(t))
		return
	}
	m, err := emslink.Decode(data)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "invalid_message", err.Error())
		return
	}
	if err := p.Check(m); err != nil {
		problem(w, http.StatusUnprocessableEntity, "invalid_message", err.Error())
		return
	}
	if o, ok := w.(*outcome); ok {
		o.typ, o.message = string(m.Type), m.ID.String()
	}
	receipt, err := s.Inbox.Record(r.Context(), p.ID, p.Reads, m)
	switch {
	case errors.Is(err, emslink.ErrUnknownReference):
		problem(w, http.StatusNotFound, "unknown_reference", "no such incident, request or handover was shared with this partner")
	case errors.Is(err, emslink.ErrInvalid):
		problem(w, http.StatusUnprocessableEntity, "invalid_message", err.Error())
	case errors.Is(err, emslink.ErrHandoverWithdrawn):
		problem(w, http.StatusConflict, "handover_withdrawn", "Sauti has withdrawn this handover; if the patient is with you, call Sauti")
	case errors.Is(err, emslink.ErrConflict):
		problem(w, http.StatusConflict, "message_id_reused", "this message_id was used for a different message")
	case err != nil:
		s.fail(w, r, p, err)
	case receipt.Duplicate:
		done(w, http.StatusOK, result{m.ID.String(), "duplicate", receipt.Request})
	default:
		done(w, http.StatusCreated, result{m.ID.String(), "recorded", receipt.Request})
	}
}

func done(w http.ResponseWriter, status int, r result) {
	if o, ok := w.(*outcome); ok {
		o.code = r.Result
	}
	write(w, status, "application/json", r)
}

type place struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	DHIS2OrgUnitID   string `json:"dhis2_orgunit_id,omitempty"`
	MFLCode          string `json:"mfl_code,omitempty"`
	FacilityLevel    string `json:"facility_level,omitempty"`
	DispatchCentreID string `json:"dispatch_centre_id,omitempty"`
}

type referenceData struct {
	Version    string  `json:"version"`
	Status     string  `json:"status"`
	Wards      []place `json:"wards"`
	Facilities []place `json:"facilities"`
}

// reference lists wards and facilities, so that both systems name a place the
// same way. It leaves out telephone numbers, also those of institutions.
func (s *Server) reference(w http.ResponseWriter, _ *http.Request, _ emslink.Partner) {
	places := s.Places()
	out := referenceData{Version: places.Version, Status: places.Status, Wards: []place{}, Facilities: []place{}}
	for _, x := range places.Wards {
		out.Wards = append(out.Wards, place{ID: x.ID, Name: x.Name.EN, DHIS2OrgUnitID: x.DHIS2OrgUnitID, DispatchCentreID: x.DispatchHubID})
	}
	for _, x := range places.Facilities {
		out.Facilities = append(out.Facilities, place{ID: x.ID, Name: x.Name.EN, DHIS2OrgUnitID: x.DHIS2OrgUnitID, MFLCode: x.MFLCode, FacilityLevel: string(x.Level)})
	}
	write(w, http.StatusOK, "application/json", out)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, p emslink.Partner, err error) {
	s.Log.ErrorContext(r.Context(), "ems link request failed", "partner", p.ID, "err", err)
	w.Header().Set("Retry-After", "5")
	problem(w, http.StatusServiceUnavailable, "unavailable", "try again; a message that was already recorded is not recorded twice")
}

// problem answers in the RFC 9457 form.
func problem(w http.ResponseWriter, status int, code, detail string) {
	if o, ok := w.(*outcome); ok {
		o.code = code
	}
	write(w, status, "application/problem+json", struct {
		Title  string `json:"title"`
		Status int    `json:"status"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}{http.StatusText(status), status, code, detail})
}

func write(w http.ResponseWriter, status int, contentType string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n')) //nolint:gosec // G705: always JSON with nosniff, never HTML
}
