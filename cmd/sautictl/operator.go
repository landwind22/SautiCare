package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// dsnFlag is --dsn, or SAUTI_DSN: a password on the command line stays in the
// shell's history and is shown to every user by ps (F-49). The variable is set
// after the flag is defined, or -h would print it as the default.
func dsnFlag(fs *flag.FlagSet, usage string) *string {
	dsn := fs.String("dsn", "", usage+" (default $SAUTI_DSN)")
	*dsn = os.Getenv("SAUTI_DSN")
	return dsn
}

// operator is where a confirmation is typed, nil when nobody is at a terminal,
// and where it is asked for. That is not the output: in a file, nobody would
// see the question.
var operator = func() (io.Reader, io.Writer) {
	fi, err := os.Stdin.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return nil, nil
	}
	// /dev/null is a character device too: cron and systemd give it.
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return nil, nil
	}
	return os.Stdin, os.Stderr
}

// confirm makes the operator type the word before a change that callers or
// responders feel at once (F-48): a command taken from the shell's history
// under pressure stops here. Without a terminal, --yes is the confirmation.
func confirm(yes bool, word, effect string) error {
	if yes {
		return nil
	}
	in, ask := operator()
	if in == nil {
		return errors.New("nobody is at a terminal to confirm: add --yes to go ahead")
	}
	fmt.Fprintf(ask, "%s\nType %q to go ahead: ", effect, word)
	// The limit is for a device that never ends a line, such as /dev/zero. A
	// line that is cut short, there or by the end of the input, confirms nothing.
	typed, err := bufio.NewReader(io.LimitReader(in, 64)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err != nil || strings.TrimSpace(typed) != word {
		return errors.New("not confirmed: nothing changed")
	}
	return nil
}
