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

// operator is where a confirmation is typed: nil when nobody is at a terminal.
var operator = func() io.Reader {
	if fi, err := os.Stdin.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	return os.Stdin
}

// confirm makes the operator type the word before a change that callers or
// responders feel at once (F-48): a command taken from the shell's history
// under pressure stops here. Without a terminal, --yes is the confirmation.
func confirm(out io.Writer, yes bool, word, effect string) error {
	if yes {
		return nil
	}
	in := operator()
	if in == nil {
		return errors.New("nobody is at a terminal to confirm: add --yes to go ahead")
	}
	fmt.Fprintf(out, "%s\nType %q to go ahead: ", effect, word)
	typed, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSpace(typed) != word {
		return errors.New("not confirmed: nothing changed")
	}
	return nil
}
