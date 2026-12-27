package sim

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"sautihealth.com/sauti/internal/platform/egress"
)

// A test presses a key when Playing names a prompt. The IVR ignores a key that
// comes before PlaybackStarted, so Playing must not be ahead of that event.
func TestPlayingIsNeverAheadOfItsEvent(t *testing.T) {
	f := NewFakeARI("sauti", "test")
	t.Cleanup(f.Close)
	f.SetPlaybackDuration(-1)
	active := func() string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.active["chan-1"]
	}
	eventually := func(what string, get func() string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); get() != "p-1"; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}

	f.emitMu.Lock() // the event waits
	release := sync.OnceFunc(f.emitMu.Unlock)
	t.Cleanup(release) // before Close, which waits for the handler
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.URL()+"/ari/channels/chan-1/play/p-1?media=sound:hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("sauti", "test")
	client := egress.NewClient([]string{"127.0.0.1"}, 10*time.Second)
	done := make(chan error, 1)
	go func() {
		res, err := client.Do(req)
		if err == nil {
			err = res.Body.Close()
		}
		done <- err
	}()
	eventually("the prompt to start", active)
	early := f.Playing("chan-1")
	release()
	if early != "" {
		t.Errorf("Playing says %q before its event is on the stream", early)
	}
	eventually("the prompt that plays", func() string { return f.Playing("chan-1") })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	f.FinishPlayback("p-1")
	if got := f.Playing("chan-1"); got != "" {
		t.Errorf("Playing says %q after the prompt ended", got)
	}
}
