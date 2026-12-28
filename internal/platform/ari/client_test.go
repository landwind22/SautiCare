package ari

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/platform/sim"
)

// secret returns a random credential: no password literal in the repository.
func secret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func newPair(t *testing.T) (*sim.FakeARI, *Client) {
	t.Helper()
	pw := secret(t)
	f := sim.NewFakeARI("sauti", pw)
	t.Cleanup(f.Close)
	c, err := New(Config{BaseURL: f.URL(), User: "sauti", Password: pw, App: "sauti-ivr", Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	c.backoff = 10 * time.Millisecond
	return f, c
}

func stream(t *testing.T, c *Client) (<-chan Event, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan Event, 64)
	go func() { _ = c.Events(ctx, func(e Event) { ch <- e }) }()
	t.Cleanup(cancel)
	return ch, cancel
}

func next(t *testing.T, ch <-chan Event, typ string) Event {
	t.Helper()
	timeout := time.After(3 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Type == typ {
				return e
			}
		case <-timeout:
			t.Fatalf("no %s event", typ)
		}
	}
}

func TestClientParsesStasisStartCallerID(t *testing.T) {
	f, c := newPair(t)
	ch, _ := stream(t, c)
	<-f.Connected()
	f.StartCall("chan-1", "+256772123456")
	e := next(t, ch, EventStasisStart)
	if e.ChannelID != "chan-1" || e.CallerNumber != "+256772123456" {
		t.Fatalf("event = %+v", e)
	}
	f.Press("chan-1", "4")
	if d := next(t, ch, EventDTMF); d.Digit != "4" || d.ChannelID != "chan-1" {
		t.Fatalf("dtmf = %+v", d)
	}
}

func TestClientAnswersPlaysAndHangsUp(t *testing.T) {
	f, c := newPair(t)
	ctx := context.Background()
	if err := c.Answer(ctx, "chan-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Play(ctx, "chan-1", "pb-1", []string{"sauti/en/danger", "sauti/en/press-1"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Hangup(ctx, "chan-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /ari/channels/chan-1/answer", "POST /ari/channels/chan-1/play/pb-1", "DELETE /ari/channels/chan-1"}
	if got := f.Requests(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	if p := f.Plays("chan-1"); len(p) != 1 || !reflect.DeepEqual(p[0], []string{"sauti/en/danger", "sauti/en/press-1"}) || !f.HungUp("chan-1") {
		t.Fatalf("plays %v hung up %v", p, f.HungUp("chan-1"))
	}
	if err := c.Play(ctx, "chan/../x", "pb", []string{"s"}); err == nil {
		t.Fatal("a channel ID with a path separator was sent")
	}
}

// ADR-0073: the calls that Sauti places have IDs that any instance can count, and
// a call that is put through carries the wish to come back.
func TestClientNamesItsCallsAndAsksForTheirReturn(t *testing.T) {
	f, plain := newPair(t)
	ctx := context.Background()
	if id, err := plain.Originate(ctx, "PJSIP/1@t", "912", nil, time.Second); err != nil || id != "out-1" {
		t.Errorf("without a prefix Asterisk chooses the ID: %q %v", id, err)
	}
	cfg := plain.cfg
	cfg.ChannelPrefix = "sauti-out-"
	named, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	first, err1 := named.Originate(ctx, "PJSIP/1@t", "912", nil, time.Second)
	second, err2 := named.Originate(ctx, "PJSIP/1@t", "912", nil, time.Second)
	if err1 != nil || err2 != nil || first == second || !strings.HasPrefix(first, "sauti-out-") || !strings.HasPrefix(second, "sauti-out-") {
		t.Errorf("IDs %q %q, %v %v", first, second, err1, err2)
	}
	cfg.ChannelPrefix = "a/../b"
	if _, err := New(cfg); err == nil {
		t.Error("a prefix that would change the request's path was accepted")
	}

	f.StartCall("chan-1", "")
	if err := named.SetReturn(ctx, "chan-1"); err != nil {
		t.Fatal(err)
	}
	if err := named.SetReturn(ctx, "chan/../x"); err == nil {
		t.Error("a channel ID with a path separator was sent")
	}
	if err := named.Continue(ctx, "chan-1", "sauti-ivr-fallback", "s", 1); err != nil {
		t.Fatal(err)
	}
	chans, err := named.ListChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, ch := range chans {
		ids[ch.ID] = ch.Context
	}
	if want := map[string]string{"out-1": "", first: "", second: "", "chan-1": "sauti-ivr-fallback"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("channels and where they are = %v, want %v", ids, want)
	}
	if !f.NobodyAnswers("chan-1") || f.NobodyAnswers("chan-1") {
		t.Error("the call must come back once")
	}
}

func TestClientReconnects(t *testing.T) {
	f, c := newPair(t)
	ch, _ := stream(t, c)
	<-f.Connected()
	f.DropStreams()
	<-f.Connected()
	f.StartCall("chan-2", "")
	if e := next(t, ch, EventStasisStart); e.ChannelID != "chan-2" || e.CallerNumber != "" {
		t.Fatalf("after reconnect: %+v", e)
	}
}

func TestClientRejectsWrongCredentials(t *testing.T) {
	f := sim.NewFakeARI("sauti", secret(t))
	defer f.Close()
	c, err := New(Config{BaseURL: f.URL(), User: "sauti", Password: secret(t), App: "sauti-ivr"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Answer(context.Background(), "chan-1"); err == nil {
		t.Fatal("401 accepted")
	}
}

// Sauti records nothing (Build Prompt §10.2, §10.5): the client has no way
// to start a recording, snoop a channel or stream media out. Its only bridge
// is a plain mixing bridge for the masked bridge (ADR-0028).
func TestNoRecordingEndpointsUsed(t *testing.T) {
	ty := reflect.TypeOf(&Client{})
	for i := range ty.NumMethod() {
		name := strings.ToLower(ty.Method(i).Name)
		for _, banned := range []string{"record", "snoop", "external"} {
			if strings.Contains(name, banned) {
				t.Errorf("client method %s", ty.Method(i).Name)
			}
		}
	}
}

func TestNewValidatesConfig(t *testing.T) {
	p := secret(t)
	for _, cfg := range []Config{
		{BaseURL: "", User: "u", Password: p, App: "a"},
		{BaseURL: "ftp://x", User: "u", Password: p, App: "a"},
		{BaseURL: "http://10.0.0.5:8088", User: "u", Password: p, App: "a"}, // the password would cross the network in clear
		{BaseURL: "https://x", User: "", Password: p, App: "a"},
		{BaseURL: "https://x", User: "u", Password: "", App: "a"},
		{BaseURL: "https://x", User: "u", Password: p, App: ""},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
	for _, base := range []string{"http://127.0.0.1:8088", "http://[::1]:8088", "http://localhost:8088", "https://pbx.example:8089"} {
		if _, err := New(Config{BaseURL: base, User: "u", Password: p, App: "a"}); err != nil {
			t.Errorf("%s refused: %v", base, err)
		}
	}
}

// Outbound alert calls (M2 Part B): originate dials an endpoint into this
// Stasis application with arguments, and the answered call's StasisStart
// carries them back. Nothing else (no recording) is asked of Asterisk.
func TestClientOriginatesAndReadsStasisArgs(t *testing.T) {
	f, c := newPair(t)
	ch, _ := stream(t, c)
	<-f.Connected()
	id, err := c.Originate(context.Background(), "PJSIP/+256772000301@sauti-trunk", "+256000000099", []string{"alert", "att-1"}, 30*time.Second)
	if err != nil || id == "" {
		t.Fatalf("originate: %q %v", id, err)
	}
	o := f.Originated()
	if len(o) != 1 || o[0].Get("endpoint") != "PJSIP/+256772000301@sauti-trunk" || o[0].Get("app") != "sauti-ivr" ||
		o[0].Get("appArgs") != "alert,att-1" || o[0].Get("timeout") != "30" || o[0].Get("callerId") != "+256000000099" {
		t.Fatalf("originate request %v", o)
	}
	f.Answered(id, "alert", "att-1")
	if e := next(t, ch, EventStasisStart); e.ChannelID != id || !reflect.DeepEqual(e.Args, []string{"alert", "att-1"}) {
		t.Fatalf("StasisStart %+v", e)
	}
	if _, err := c.Originate(context.Background(), "PJSIP/x", "", []string{"a,b"}, time.Second); err == nil {
		t.Fatal("an argument with a comma was sent")
	}
}

// The masked bridge (ADR-0028): a mixing bridge, the two legs added, then
// destroyed — no recording option is ever sent.
func TestClientMixingBridge(t *testing.T) {
	f, c := newPair(t)
	ctx := context.Background()
	if err := c.CreateBridge(ctx, "b-1"); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"chan-1", "chan-2"} {
		if err := c.AddToBridge(ctx, "b-1", ch); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.Bridged("b-1"); !reflect.DeepEqual(got, []string{"chan-1", "chan-2"}) {
		t.Fatalf("bridged %v", got)
	}
	if err := c.DestroyBridge(ctx, "b-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /ari/bridges/b-1", "POST /ari/bridges/b-1/addChannel", "POST /ari/bridges/b-1/addChannel", "DELETE /ari/bridges/b-1"}
	if got := f.Requests(); !reflect.DeepEqual(got, want) {
		t.Fatalf("requests = %v, want %v", got, want)
	}
	if q := f.BridgeQuery("b-1"); q.Get("type") != "mixing" || len(q) != 1 {
		t.Fatalf("bridge created with %v, want only type=mixing", q)
	}
	if err := c.CreateBridge(ctx, "b/../x"); err == nil {
		t.Fatal("a bridge ID with a path separator was sent")
	}
}

// Part C review I2, I3: before a leg joins the bridge its caller ID becomes
// Sauti's number (the other party is never sent the real one as a
// connected-line update); a ringback tone plays while the other phone rings;
// only sound and the ring tone are ever played.
func TestClientCallerIDAndRingback(t *testing.T) {
	f, c := newPair(t)
	ctx := context.Background()
	if err := c.SetCallerID(ctx, "chan-1", "+256800100100"); err != nil {
		t.Fatal(err)
	}
	if got := f.CallerID("chan-1"); got != "+256800100100" {
		t.Fatalf("caller ID %q", got)
	}
	if err := c.SetCallerID(ctx, "chan-1", "x\\n"); err == nil {
		t.Fatal("a caller ID that is not a number was sent")
	}
	if err := c.Play(ctx, "chan-1", "pb-1", []string{"sauti/en/bridge-connecting", RingbackTone}); err != nil {
		t.Fatal(err)
	}
	if err := c.Play(ctx, "chan-1", "pb-2", []string{"recording:x"}); err == nil {
		t.Fatal("a non-sound media was played")
	}
	if EventChannelDestroyed != "ChannelDestroyed" {
		t.Fatal("ChannelDestroyed")
	}
}

// CodeRabbit PR #11 (4560453637): a new outbound leader asks Asterisk whether
// each channel it holds a coordinator line for still exists (GET
// /ari/channels/{id}): 404 means gone; any other failure is an error, never
// "gone" (a line in use must not be rung again).
func TestClientChannelExists(t *testing.T) {
	f, c := newPair(t)
	ctx := context.Background()
	id, err := c.Originate(ctx, "PJSIP/coordinators", "", []string{"escalation"}, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := c.ChannelExists(ctx, id); err != nil || !ok {
		t.Fatalf("a placed call: %v %v", ok, err)
	}
	f.Answered("chan-9", "escalation")
	f.Hangup("chan-9") // the far end hung up
	if err := c.Hangup(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{id, "chan-9", "never-seen"} {
		if ok, err := c.ChannelExists(ctx, ch); err != nil || ok {
			t.Fatalf("%s: %v %v, want gone", ch, ok, err)
		}
	}
	if _, err := c.ChannelExists(ctx, "chan/../x"); err == nil {
		t.Fatal("a channel ID with a path separator was sent")
	}
	wrong, err := New(Config{BaseURL: f.URL(), User: "sauti", Password: secret(t), App: "sauti-ivr"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := wrong.ChannelExists(ctx, "chan-9"); err == nil || ok {
		t.Fatalf("a refused request read as an answer: %v %v", ok, err)
	}
}

// ListChannels names each channel's Stasis application, so ivr-controller can
// find the calls parked in its own application after a reconnect.
func TestClientListsChannelsWithTheirApplication(t *testing.T) {
	f, c := newPair(t)
	f.StartCall("chan-9", "+256772123456")
	got, err := c.ListChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []Channel{{ID: "chan-9", App: "sauti-ivr", Args: []string{"sauti-bridge", "sauti-return"}}}) {
		t.Fatalf("channels %+v", got)
	}
}

// Stream calls connected on every (re)connect, before that connection's
// first event is handled.
func TestClientStreamReportsEachConnect(t *testing.T) {
	f, c := newPair(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan string, 64)
	go func() {
		_ = c.Stream(ctx, func() { ch <- "connected" }, func(e Event) { ch <- e.Type })
	}()
	<-f.Connected()
	f.DropStreams()
	<-f.Connected()
	f.StartCall("chan-2", "")
	var seen []string
	for len(seen) < 3 {
		select {
		case s := <-ch:
			seen = append(seen, s)
		case <-time.After(3 * time.Second):
			t.Fatalf("seen %v", seen)
		}
	}
	if !reflect.DeepEqual(seen, []string{"connected", "connected", EventStasisStart}) {
		t.Fatalf("seen %v", seen)
	}
}

// A handed-over call carries its reference in SAUTI_REF, which the fallback
// dialplan shows the coordinator after "SAUTI" (rule 5): digits and spaces
// only.
func TestClientSetsReference(t *testing.T) {
	f, c := newPair(t)
	ctx := context.Background()
	if err := c.SetReference(ctx, "chan-1", "123 456 7894"); err != nil {
		t.Fatal(err)
	}
	if got := f.Reference("chan-1"); got != "123 456 7894" {
		t.Fatalf("reference %q", got)
	}
	for _, bad := range []string{"", "x\"<1>", "123\n", "SAUTI 123"} {
		if err := c.SetReference(ctx, "chan-1", bad); err == nil {
			t.Fatalf("reference %q was sent", bad)
		}
	}
}

// A recording Asterisk could not play finishes with state "failed" (F-03):
// the controller must not take it as heard.
func TestDecodePlaybackFailedState(t *testing.T) {
	e, err := decodeEvent([]byte(`{"type":"PlaybackFinished","playback":{"id":"p","state":"failed","target_uri":"channel:ch1"}}`))
	if err != nil || e.PlaybackID != "p" || e.ChannelID != "ch1" || e.PlaybackState != PlaybackFailed {
		t.Fatalf("event %+v, err %v", e, err)
	}
}

// Review R1: Asterisk answers 404 (gone) or 409 (not in the application) for
// a channel another actor has moved on; the controller must tell that from a
// failure, so the client reports it as ErrNotInStasis.
func TestClientReportsAChannelNoLongerInTheApplication(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusConflict} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		c, err := New(Config{BaseURL: srv.URL, User: "sauti", Password: secret(t), App: "sauti-ivr"})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Continue(context.Background(), "ch1", "sauti-ivr-fallback", "s", 1); !errors.Is(err, ErrNotInStasis) {
			t.Errorf("%d: %v, want ErrNotInStasis", code, err)
		}
		srv.Close()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()
	c, _ := New(Config{BaseURL: srv.URL, User: "sauti", Password: secret(t), App: "sauti-ivr"})
	if err := c.Continue(context.Background(), "ch1", "sauti-ivr-fallback", "s", 1); err == nil || errors.Is(err, ErrNotInStasis) {
		t.Errorf("500: %v", err)
	}
}

// PR #14 review: a channel continued into the dialplan is still live but no
// longer in the application, so a fresh controller does not take it for an
// orphan.
func TestAContinuedChannelLeavesTheApplication(t *testing.T) {
	f, c := newPair(t)
	f.StartCall("chan-9", "+256772123456")
	if err := c.Continue(context.Background(), "chan-9", "sauti-ivr-fallback", "s", 1); err != nil {
		t.Fatal(err)
	}
	got, err := c.ListChannels(context.Background())
	if err != nil || !reflect.DeepEqual(got, []Channel{{ID: "chan-9", Context: "sauti-ivr-fallback"}}) {
		t.Fatalf("channels %+v %v", got, err)
	}
}

// A call can have an ID that the caller chooses, so that a later process finds it.
func TestOriginateAsNamesTheChannel(t *testing.T) {
	answer := ""
	var asked url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query()
		_, _ = fmt.Fprintf(w, `{"id":%q}`, answer)
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, User: "u", Password: t.Name(), App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	answer = "desk-1"
	if err := c.OriginateAs(t.Context(), "desk-1", "PJSIP/1@t", "", []string{"x"}, time.Second); err != nil || asked.Get("channelId") != "desk-1" {
		t.Errorf("err = %v, asked %v", err, asked)
	}
	answer = "other"
	if err := c.OriginateAs(t.Context(), "desk-1", "PJSIP/1@t", "", nil, time.Second); err == nil {
		t.Error("another channel was taken for the one that was asked for")
	}
	if err := c.OriginateAs(t.Context(), "a/b", "PJSIP/1@t", "", nil, time.Second); err == nil {
		t.Error("an ID that would change the path was sent")
	}
}

// Every live channel is listed, however many there are: about 400 bytes each,
// so some 160 calls used to overrun the limit, and no call lost in a restart
// was ever found again.
func TestAllChannelsOfABusyAsteriskAreListed(t *testing.T) {
	const calls = 2000
	pad := strings.Repeat("x", 400)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ari/channels":
			_, _ = w.Write([]byte("["))
			for i := range calls {
				if i > 0 {
					_, _ = w.Write([]byte(","))
				}
				_, _ = fmt.Fprintf(w, `{"id":"c-%d","name":%q,"state":"Up","dialplan":{"app_name":"Stasis","app_data":"sauti-alerts,bridge-leg,the-call"}}`, i, pad)
			}
			_, _ = w.Write([]byte("]"))
		default:
			_, _ = w.Write([]byte(`{"id":"` + strings.Repeat("y", 70<<10) + `"}`))
		}
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, User: "u", Password: t.Name(), App: "a"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.ListChannels(t.Context())
	if err != nil || len(got) != calls || !reflect.DeepEqual(got[calls-1], Channel{ID: "c-1999", App: "sauti-alerts", Args: []string{"bridge-leg", "the-call"}, Up: true}) {
		t.Fatalf("%d channels, %v", len(got), err)
	}
	// An answer about one thing keeps its small bound, and says so.
	if _, err := c.Version(t.Context()); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("an oversize answer: %v", err)
	}
}

func TestClientListsBridgesAndTheVersion(t *testing.T) {
	f, c := newPair(t)
	ctx := t.Context()
	if err := c.CreateBridge(ctx, "bridge-1"); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"a", "b"} {
		if err := c.AddToBridge(ctx, "bridge-1", ch); err != nil {
			t.Fatal(err)
		}
	}
	got, err := c.ListBridges(ctx)
	if err != nil || !reflect.DeepEqual(got, map[string][]string{"bridge-1": {"a", "b"}}) {
		t.Fatalf("bridges %v %v", got, err)
	}
	if v, err := c.Version(ctx); err != nil || v != "22.10.1" {
		t.Fatalf("version %q %v", v, err)
	}
	_ = f
}

func TestSupportedAsteriskReleases(t *testing.T) {
	for v, want := range map[string]bool{
		MinimumVersion: true, "22.10.2": true, "22.11.0": true, "22.100.0": true,
		"22.10.0": false, "22.9.9": false, "22.2.10": false, "20.21.0": false, "23.5.0": false,
		"22.11.0-rc1": false, "certified-22.8-cert3": false, "GIT-22-abc": false, "": false,
	} {
		if got := Supported(v); got != want {
			t.Errorf("Supported(%q) = %v, want %v", v, got, want)
		}
	}
}
