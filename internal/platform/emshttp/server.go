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
	"mime"
	"net/http"
	"slices"
	"strconv"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/location"
)

const (
	maxBody      = 16 << 10
	defaultLimit = 50
	maxLimit     = 200
)

// Partner is one system that holds a client certificate. It reads what is in
// its scope and sends only the listed types.
type Partner struct {
	ID    string
	Reads emslink.Scope
	Sends []emslink.Type
}

// EMS912 is the 912 call and dispatch centre's part of the contract.
func EMS912() Partner {
	return Partner{ID: "ems-912",
		Reads: emslink.Scope{Types: []emslink.Type{emslink.IncidentCreated, emslink.IncidentUpdated, emslink.AmbulanceRequested, emslink.AmbulanceWithdrawn, emslink.ErasureRequested}},
		Sends: []emslink.Type{emslink.IncidentAcknowledged, emslink.AmbulanceReported}}
}

// Facility is the contract for a system that serves the listed facilities. It
// sees and confirms only their handovers. Each system needs an ID of its own.
func Facility(id string, facilities ...string) Partner {
	return Partner{ID: id, Reads: emslink.Scope{Types: []emslink.Type{emslink.HandoverRecorded, emslink.ErasureRequested}, Facilities: facilities},
		Sends: []emslink.Type{emslink.HandoverConfirmed}}
}

// Pin identifies a certificate by the SHA-256 of its public key. Taking a pin
// off the list ends that partner's access at once.
func Pin(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// Server is Sauti's side of the contract.
type Server struct {
	Partners map[string]Partner // by Pin
	Feed     emslink.Feed
	Inbox    emslink.Inbox
	Places   location.File
	Log      *slog.Logger
}

// TLSConfig accepts only clients whose certificate ca signed, on TLS 1.3.
func TLSConfig(cert tls.Certificate, ca *x509.CertPool) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: ca, ClientAuth: tls.RequireAndVerifyClientCert}
}

// Handler serves the contract's paths.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ems/v1/messages", s.withPartner(s.read))
	mux.HandleFunc("POST /ems/v1/messages", s.withPartner(s.receive))
	mux.HandleFunc("GET /ems/v1/reference-data", s.withPartner(s.reference))
	return mux
}

func (s *Server) withPartner(next func(http.ResponseWriter, *http.Request, Partner)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			problem(w, http.StatusUnauthorized, "certificate_required", "a client certificate is required")
			return
		}
		p, ok := s.Partners[Pin(r.TLS.PeerCertificates[0])]
		if !ok {
			problem(w, http.StatusForbidden, "unknown_partner", "this certificate is not on the partner list")
			return
		}
		next(w, r, p)
	}
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, p Partner) {
	limit := defaultLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxLimit {
			problem(w, http.StatusBadRequest, "invalid_limit", "limit is a number from 1 to "+strconv.Itoa(maxLimit))
			return
		}
		limit = n
	}
	page, err := s.Feed.After(r.Context(), p.Reads, r.URL.Query().Get("after"), limit)
	if errors.Is(err, emslink.ErrCursor) {
		problem(w, http.StatusBadRequest, "invalid_cursor", "after must be a next value from an earlier answer")
		return
	}
	if err != nil {
		s.fail(w, r, p, err)
		return
	}
	write(w, http.StatusOK, "application/json", page)
}

type result struct {
	MessageID string `json:"message_id"`
	Result    string `json:"result"`
}

func (s *Server) receive(w http.ResponseWriter, r *http.Request, p Partner) {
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
	m, err := emslink.Decode(data)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "invalid_message", err.Error())
		return
	}
	if !slices.Contains(p.Sends, m.Type) {
		problem(w, http.StatusForbidden, "type_not_allowed", "this partner does not send "+string(m.Type))
		return
	}
	recorded, err := s.Inbox.Record(r.Context(), p.ID, p.Reads, m)
	switch {
	case errors.Is(err, emslink.ErrUnknownReference):
		problem(w, http.StatusNotFound, "unknown_reference", "no such incident, request or handover was shared with this partner")
	case errors.Is(err, emslink.ErrConflict):
		problem(w, http.StatusConflict, "message_id_reused", "this message_id was used for a different message")
	case err != nil:
		s.fail(w, r, p, err)
	case recorded:
		write(w, http.StatusCreated, "application/json", result{m.ID.String(), "recorded"})
	default:
		write(w, http.StatusOK, "application/json", result{m.ID.String(), "duplicate"})
	}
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
func (s *Server) reference(w http.ResponseWriter, _ *http.Request, _ Partner) {
	out := referenceData{Version: s.Places.Version, Status: s.Places.Status, Wards: []place{}, Facilities: []place{}}
	for _, x := range s.Places.Wards {
		out.Wards = append(out.Wards, place{ID: x.ID, Name: x.Name.EN, DHIS2OrgUnitID: x.DHIS2OrgUnitID, DispatchCentreID: x.DispatchHubID})
	}
	for _, x := range s.Places.Facilities {
		out.Facilities = append(out.Facilities, place{ID: x.ID, Name: x.Name.EN, DHIS2OrgUnitID: x.DHIS2OrgUnitID, MFLCode: x.MFLCode, FacilityLevel: string(x.Level)})
	}
	write(w, http.StatusOK, "application/json", out)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, p Partner, err error) {
	s.Log.ErrorContext(r.Context(), "ems link request failed", "partner", p.ID, "err", err)
	w.Header().Set("Retry-After", "5")
	problem(w, http.StatusServiceUnavailable, "unavailable", "try again; a message that was already recorded is not recorded twice")
}

// problem answers in the RFC 9457 form.
func problem(w http.ResponseWriter, status int, code, detail string) {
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
