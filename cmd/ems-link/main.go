// Command ems-link is the laboratory side of the proposed link with the 912
// call and dispatch centre (ADR-0062). `demo` walks one synthetic incident
// through the contract. `sandbox` serves the contract on this computer, so that
// a partner's developer can build against it. `desk` is a page on which staff
// can practise the part of the 912 desk. Those three read no database. `serve`
// feeds the contract from the operational store of a development or test system,
// read-only (ADR-0063). The command stays on this computer and refuses production.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/env"
	"sautihealth.com/sauti/internal/platform/logging"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log := slog.New(logging.NewHandler(os.Stderr, slog.LevelInfo))
	if err := run(ctx, os.Args[1:], os.Stdout, log); err != nil {
		log.Error("ems-link stopped", "err", err)
		os.Exit(1)
	}
}

const usage = `usage:
  ems-link demo
  ems-link sandbox [-addr 127.0.0.1:7870] [-dir var/ems-sandbox] [-pace 10] [-every 2m]
  ems-link desk    [-addr 127.0.0.1:7871] [-pace 10] [-every 0]
  ems-link serve   [-addr 127.0.0.1:7870] [-dir var/ems-serve] [-facilities ID,ID] [-admin 127.0.0.1:7872] [-to URL -to-ca FILE -to-pin PIN]`

// A second call merges into the emergency before it, so the next one must begin
// before that one ends.
const (
	sandboxPace  = 10
	sandboxEvery = 2 * time.Minute
)

func run(ctx context.Context, args []string, out io.Writer, log *slog.Logger) error {
	senv, err := env.Environment()
	if err != nil {
		return err
	}
	if senv == "production" {
		return errors.New("ems-link: production needs a signed data-sharing agreement, an agreed field map, the DPO's approval of the new records, and partner certificates; refusing to start")
	}
	if len(args) == 0 {
		return errors.New(usage)
	}
	data, err := os.ReadFile(filepath.Join(env.Default("SAUTI_CONFIG_DIR", "config"), "gated", "gazetteer.yaml"))
	if err != nil {
		return err
	}
	places, err := location.ParseFile(data)
	if err != nil {
		return err
	}
	defaults := map[string]struct {
		addr, dir string
		pace      float64
		every     time.Duration
	}{"demo": {}, "sandbox": {"127.0.0.1:7870", "var/ems-sandbox", sandboxPace, sandboxEvery}, "desk": {"127.0.0.1:7871", "", 10, 0},
		"serve": {"127.0.0.1:7870", "var/ems-serve", 1, 0}}
	d, known := defaults[args[0]]
	fs := flag.NewFlagSet("ems-link", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addr := fs.String("addr", d.addr, "loopback address")
	dir := fs.String("dir", d.dir, "directory for the test certificates")
	pace := fs.Float64("pace", d.pace, "how many times faster than in life")
	admin := fs.String("admin", "127.0.0.1:7872", "loopback address for health, counters and answers")
	facilities := fs.String("facilities", "", "the facilities whose handovers the facility system may read, by ID")
	var to target
	fs.StringVar(&to.url, "to", "", "a partner's own address, to send to as well")
	fs.StringVar(&to.ca, "to-ca", "", "the authority of that partner's certificate, PEM")
	fs.StringVar(&to.pin, "to-pin", "", "the SHA-256 of that partner's public key")
	every := fs.Duration("every", d.every, "how often a new emergency begins; 0 for only the first")
	if err := fs.Parse(args[1:]); !known || err != nil || fs.NArg() > 0 || (args[0] != "demo" && *pace <= 0) || *every < 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "sandbox":
		return sandbox(ctx, places, *addr, *dir, *pace, *every, out, log)
	case "desk":
		return deskPage(ctx, places, *addr, *pace, *every, out, log)
	case "serve":
		return serve(ctx, serveConfig{addr: *addr, admin: *admin, dir: *dir, facilities: strings.FieldsFunc(*facilities, func(c rune) bool { return c == ',' }), to: to}, out, log)
	}
	return demo(ctx, places, out, log)
}

func sandbox(ctx context.Context, places location.File, addr, dir string, pace float64, every time.Duration, out io.Writer, log *slog.Logger) error {
	certs, err := keptCerts(dir)
	if err != nil {
		return err
	}
	l, err := start(ctx, practice(places, addr, certs, log))
	if err != nil {
		return err
	}
	defer l.stop()
	if err := certs.write(dir); err != nil {
		return err
	}
	p := &player{places: places, journal: l.journal, pace: pace}
	if err := p.begin(time.Now()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "Synthetic data only. An emergency runs %gx faster than in life. The test certificates in %s are valid until %s.\n\ncurl --cacert %s --cert %s --key %s %s\n",
		pace, dir, certs.desk.TLS.Leaf.NotAfter.Local().Format("2 January 15:04"),
		quoted(dir, "ca.pem"), quoted(dir, "ems-912.pem"), quoted(dir, "ems-912-key.pem"), l.url)
	go p.run(ctx, every, log)
	select {
	case <-ctx.Done():
		return nil
	case err := <-l.served:
		return err
	}
}
