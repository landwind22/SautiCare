package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// A device that never ends a line is refused, and does not fill the memory. A
// line that is cut short does not confirm what its beginning says.
func TestAnEndlessLineIsNoConfirmation(t *testing.T) {
	for _, cut := range []string{"suspend" + strings.Repeat(" ", 57) + "cancel\n", "suspend"} {
		atTerminal(t, strings.NewReader(cut))
		if err := confirm(false, "suspend", ""); err == nil {
			t.Errorf("%q confirms", cut)
		}
	}
	endless := &countingReader{}
	atTerminal(t, endless)
	if err := confirm(false, "suspend", ""); err == nil || endless.read > 1<<16 {
		t.Fatalf("%v after %d bytes", err, endless.read)
	}
	atTerminal(t, strings.NewReader("suspend\n"))
	if err := confirm(false, "suspend", ""); err != nil {
		t.Fatal(err)
	}
}

type countingReader struct{ read int }

func (r *countingReader) Read(p []byte) (int, error) {
	if r.read > 1<<20 {
		return 0, io.ErrUnexpectedEOF
	}
	clear(p)
	r.read += len(p)
	return len(p), nil
}

// F-48: cron and systemd give a command /dev/null, which is a character
// device like a terminal. Nobody can confirm there.
func TestDevNullIsNoTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdin
	os.Stdin = null
	t.Cleanup(func() { os.Stdin = was; _ = null.Close() })
	if in, _ := operator(); in != nil {
		t.Fatal("/dev/null passed for a terminal")
	}
}
