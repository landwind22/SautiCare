//go:build integration

package main

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/crypto"
	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/incident"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/egress"
	"sautihealth.com/sauti/internal/platform/emshttp"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
	"sautihealth.com/sauti/internal/platform/pg/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// Option B as a running program: a red incident in the database reaches 912 both
// ways, by its own reading and at its own address, and 912's answer comes back.
func TestServeSharesARealIncidentBothWays(t *testing.T) {
	c := pgtest.Cluster(t)
	t.Setenv("SAUTI_ENV", "test")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	t.Setenv("SAUTI_OP_READONLY_DSN", c.DSN(pg.StoreOperational, "op_readonly"))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	raw, err := os.ReadFile("../../config/gated/gazetteer.yaml")
	if err != nil {
		t.Fatal(err)
	}
	places := testPlaces(t)
	if _, err := opstore.LoadGazetteer(ctx, c.Owner(t, pg.StoreOperational), places, raw); err != nil {
		t.Fatal(err)
	}
	pool, err := pg.Connect(ctx, c.DSN(pg.StoreOperational, "op_intake"), "test", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := opstore.New(pool)

	// 912's own address, with a certificate of its own authority.
	dir := t.TempDir()
	theirs, err := emshttp.NewTestCA()
	if err != nil {
		t.Fatal(err)
	}
	cert, err := theirs.Issue("912")
	if err != nil {
		t.Fatal(err)
	}
	certs, err := newCerts() // Sauti's, which 912 must know
	if err != nil {
		t.Fatal(err)
	}
	if err := certs.write(dir); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pushed []emslink.Message
	var admin string
	during := make(chan []emslink.Thread, 1) // what the console reads while 912 takes the request
	partner := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if m, err := emslink.Decode(data); err == nil {
			mu.Lock()
			pushed = append(pushed, m)
			from := admin
			mu.Unlock()
			if m.Type == emslink.AmbulanceRequested {
				var a emshttp.Answers
				if reader, err := emshttp.NewAnswersReader(from + "/answers"); err == nil {
					a, _, _ = reader.Answers(r.Context())
				}
				during <- a.Incidents
			}
		}
		w.WriteHeader(http.StatusCreated)
	}))
	partner.TLS = emshttp.TLSConfig(cert.TLS, certs.pool)
	partner.StartTLS()
	defer partner.Close()
	ca := filepath.Join(dir, "912-ca.pem")
	if block, _ := pem.Decode(theirs.PEM()); block == nil || os.WriteFile(ca, theirs.PEM(), 0o600) != nil {
		t.Fatal("no authority")
	}

	text, stop := begin(t, ctx, "serve", "-addr", "127.0.0.1:0", "-admin", "127.0.0.1:0", "-dir", dir, "-facilities", "hc_test_1",
		"-to", partner.URL+"/in", "-to-ca", ca, "-to-pin", emshttp.Pin(cert.TLS.Leaf))
	defer stop()
	mu.Lock()
	admin = regexp.MustCompile(`http://[0-9.:]+`).FindString(text)
	mu.Unlock()
	api := regexp.MustCompile(`https://\S+/messages`).FindString(text)

	// The incident comes after the start.
	ref, err := incident.NewReference(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	o, err := store.OpenIncident(ctx, incident.OpenParams{Reference: ref, Channel: incident.ChannelUSSDAT, SessionID: uuid.NewV7(), ProviderSessionID: "ATUid_x",
		NetworkCode: "64110", IdemKey: "ussd:at:start", Phone: crypto.Sealed{KeyID: "dev:k:2", Ciphertext: []byte{1}}, PhoneMAC: crypto.MAC{KeyID: "dev:k:2", Sum: make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	mark := places.Landmarks[0]
	const answer = `{"screen":%d,"field":%q,"value":%q}`
	for i, e := range []incident.AppendParams{
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 3, "category", "trauma")},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 4, "age_band", "under_5")},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 6, "ward", mark.WardID)},
		{Type: incident.EvScreenAnswered, Payload: fmt.Appendf(nil, answer, 7, "landmark", mark.ID)},
		{Type: incident.EvClassified, Payload: []byte(`{"severity":"red"}`), LogicVersion: "tool1-test+sha256:000000000000"},
		{Type: incident.EvDispatchReady, Payload: fmt.Appendf(nil, `{"zone":{"col":%d,"row":%d},"location_quality":"landmark","gazetteer_version":%q}`, mark.Cell.Col, mark.Cell.Row, places.Version)},
	} {
		e.IncidentID, e.ActorKind, e.IdemKey = o.IncidentID, incident.ActorSystem, fmt.Sprint(i)
		if _, err := store.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	client := egress.NewClientWithTransport([]string{"127.0.0.1"}, 5*time.Second, &http.Transport{TLSClientConfig: certs.client(certs.desk)})
	read := func() (page emslink.Page) {
		t.Helper()
		res, err := client.Get(api)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		if err := json.UnmarshalRead(res.Body, &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	var page emslink.Page
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		page = read()
		mu.Lock()
		n := len(pushed)
		mu.Unlock()
		if len(page.Messages) == 1 && n == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("912 reads %d messages and was sent %d, want 1 and 1", len(page.Messages), n)
		}
	}
	got := page.Messages[0]
	if got.Reference != ref || got.Incident.AgeBand != "under_5" || got.Incident.Location.Landmark.ID != mark.ID || pushed[0].ID != got.ID {
		t.Errorf("912 reads %+v and was sent %+v", got.Incident, pushed[0].Incident)
	}
	if age := time.Since(page.AsOf); age > 5*time.Second {
		t.Errorf("as_of is %v old", age)
	}

	ack := envelope(emslink.IncidentAcknowledged, ref, time.Now())
	ack.Acknowledgement = &emslink.Acknowledgement{PartnerIncidentID: "TEST-7"}
	to912, err := emshttp.NewClient(api, []string{"127.0.0.1"}, certs.client(certs.desk), emshttp.Pin(certs.sauti.TLS.Leaf))
	if err != nil {
		t.Fatal(err)
	}
	if err := to912.Send(ctx, ack); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/answers": `"partner_incident_id":"TEST-7"`, "/readyz": "", "/metrics": "sauti_ems_withheld_incidents 0"} {
		res, err := http.Get(admin + path)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(string(data), want) {
			t.Errorf("%s: %d %s", path, res.StatusCode, data)
		}
	}
	// console-api reads the same address for the coordinators (ADR-0064).
	reader, err := emshttp.NewAnswersReader(admin + "/answers")
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := reader.Answers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Incidents) != 1 || a.Incidents[0].Reference != ref || a.Incidents[0].RequestID != nil || len(a.Incidents[0].Answers) != 1 ||
		a.Incidents[0].Answers[0].Acknowledgement.PartnerIncidentID != "TEST-7" {
		t.Errorf("console-api reads %+v", a.Incidents)
	}
	if a.LastContact == nil || time.Since(*a.LastContact) > 30*time.Second || time.Since(a.FeedReadAt) > 30*time.Second || time.Since(a.KeptSince) > time.Minute || a.KeptSince.After(*a.LastContact) || a.Withheld != 0 {
		t.Errorf("console-api reads contact %v, feed %v, kept since %v, withheld %d", a.LastContact, a.FeedReadAt, a.KeptSince, a.Withheld)
	}
	// The responder asks for an ambulance. 912 has the request once its address
	// took it: nobody here asks for a following page.
	if _, err := store.FlagIncident(ctx, o.IncidentID, 0, incident.FlagAmbulanceNeeded, "ask"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		threads, _, err := reader.Answers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if x := threads.Incidents[0]; x.RequestID != nil && x.PublishedAt != nil && x.Received && !x.NotGiven && !x.Answered {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("console-api reads %+v, want a request that 912 has", threads.Incidents)
		}
	}
	if x := <-during; len(x) != 1 || x[0].RequestID == nil || x[0].Received || x[0].NotGiven {
		t.Errorf("while 912 takes the request, console-api reads %+v, want that nobody can tell", x)
	}
	// A new gazetteer version shows in the reference data without a restart.
	next := []byte(strings.Replace(string(raw), `version: "`+places.Version+`"`, `version: "next"`, 1))
	f, err := location.ParseFile(next)
	if err != nil || f.Version != "next" {
		t.Fatal(f.Version, err)
	}
	if _, err := opstore.LoadGazetteer(ctx, c.Owner(t, pg.StoreOperational), f, next); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(4 * placesEvery); ; time.Sleep(200 * time.Millisecond) {
		res, err := client.Get(strings.TrimSuffix(api, "messages") + "reference-data")
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if strings.Contains(string(data), `"version":"next"`) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("the reference data is still %.80s", data)
		}
	}
	if err := run(ctx, []string{"serve", "-addr", "127.0.0.1:0", "-admin", "127.0.0.1:0", "-dir", t.TempDir(), "-facilities", "nowhere"}, io.Discard, quiet); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("a facility that nobody knows: err = %v", err)
	}
}
