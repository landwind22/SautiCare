package main

import (
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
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

// F-48: a command of cron or systemd has no terminal. Nobody can confirm there,
// whatever its input says.
func TestNobodyConfirmsWithoutATerminal(t *testing.T) {
	const inner = "SAUTI_TEST_WITHOUT_TERMINAL"
	if os.Getenv(inner) != "" {
		if err := confirm(false, "suspend", ""); err == nil || !strings.Contains(err.Error(), "nobody is at a terminal") {
			t.Fatal(err)
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestNobodyConfirmsWithoutATerminal$")
	cmd.Env = append(os.Environ(), inner+"=1")
	cmd.Stdin = strings.NewReader("suspend\n")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // a session of its own has no terminal
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
