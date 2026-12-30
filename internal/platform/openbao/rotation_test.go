package openbao

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/crypto"
)

// rotating is an OpenBao whose current key and valid token can change.
type rotating struct {
	mu            sync.Mutex
	current, prev string
	token         string
	reads         int
	down          bool
	onRead        func()
}

func (b *rotating) set(change func(*rotating)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b)
}

func (b *rotating) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case strings.HasSuffix(r.URL.Path, "/sys/health"):
		answer(map[string]bool{"initialized": true})
	case strings.HasSuffix(r.URL.Path, "/approle/login"):
		answer(map[string]any{"auth": map[string]string{"client_token": b.token}})
	case b.down:
		w.WriteHeader(http.StatusServiceUnavailable)
	case r.Header.Get("X-Vault-Token") != b.token:
		w.WriteHeader(http.StatusForbidden)
	case strings.Contains(r.URL.Path, "/data/"):
		b.reads++
		if b.onRead != nil {
			b.onRead()
		}
		secret := map[string]string{"current_id": b.current, "current_wrapped": "w"}
		if b.prev != "" {
			secret["previous_id"], secret["previous_wrapped"] = b.prev, "w"
		}
		answer(map[string]any{"data": map[string]any{"data": secret}})
	default:
		answer(map[string]any{"data": map[string]string{"plaintext": base64.StdEncoding.EncodeToString(make([]byte, 32))}})
	}
}

func openRotating(t *testing.T) (*rotating, *Store) {
	t.Helper()
	bao := &rotating{current: "k1", token: "first"}
	srv := httptest.NewServer(bao)
	t.Cleanup(srv.Close)
	s, err := Open(t.Context(), Config{Addr: srv.URL, RoleID: "role", SecretID: "synthetic", AllowLoopback: true, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return bao, s
}

// A number sealed after a key rotation opens without a restart, also when the
// token from the start of the process has run out.
func TestByIDReadsTheKeysAgainAfterARotation(t *testing.T) {
	bao, s := openRotating(t)
	bao.set(func(b *rotating) { b.current, b.prev, b.token = "k2", "k1", "second" })
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if k, err := s.ByID(t.Context(), "k2"); err != nil || k.ID != "k2" || len(k.Key) != 32 {
				t.Errorf("the new key: %+v, %v", k.ID, err)
			}
		})
	}
	wg.Wait()
	if _, err := s.ByID(t.Context(), "k1"); err != nil {
		t.Errorf("the key before it: %v", err)
	}
	if k, err := s.Current(t.Context(), crypto.ClassIdentifiers); err != nil || k.ID != "k2" {
		t.Errorf("new numbers are sealed with %q, %v", k.ID, err)
	}
	if bao.reads != 2 {
		t.Errorf("the keys were read %d times, want once at the start and once for everybody", bao.reads)
	}
}

func TestByIDLimitsHowOftenItReadsTheKeys(t *testing.T) {
	bao, s := openRotating(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	for range 50 {
		if _, err := s.ByID(t.Context(), "destroyed"); !errors.Is(err, crypto.ErrUnknownKey) {
			t.Fatalf("a destroyed key: %v", err)
		}
	}
	if bao.reads != 2 {
		t.Errorf("the keys were read %d times", bao.reads)
	}
	now = now.Add(reloadEvery)
	bao.set(func(b *rotating) { b.down = true })
	if _, err := s.ByID(t.Context(), "k2"); !errors.Is(err, crypto.ErrUnknownKey) || !errors.Is(err, ErrUnreachable) {
		t.Errorf("OpenBao is down: %v", err)
	}
	if _, err := s.ByID(t.Context(), "k1"); err != nil {
		t.Errorf("a failed reading lost the keys that were there: %v", err)
	}
	now = now.Add(reloadEvery)
	gone, cancel := context.WithCancel(t.Context())
	// The browser goes away while its call reads the keys. It does not wait for the
	// answer, which is for everybody.
	answer := make(chan struct{})
	bao.set(func(b *rotating) {
		b.down, b.current, b.prev = false, "k2", "k1"
		b.onRead = func() { cancel(); <-answer }
	})
	if _, err := s.ByID(gone, "k2"); !errors.Is(err, context.Canceled) {
		t.Errorf("a caller that has gone away gets %v", err)
	}
	close(answer)
	if _, err := s.ByID(t.Context(), "k2"); err != nil {
		t.Errorf("OpenBao is back: %v", err)
	}
}
