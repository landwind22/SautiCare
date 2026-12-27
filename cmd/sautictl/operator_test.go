package main

import (
	"os"
	"testing"
)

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
