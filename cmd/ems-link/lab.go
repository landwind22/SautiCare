package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/location"
	"sautihealth.com/sauti/internal/platform/emshttp"
	"sautihealth.com/sauti/internal/platform/metrics"
)

// certs are the sandbox's test certificates.
type certs struct {
	pool                  *x509.CertPool
	ca                    []byte
	sauti, desk, facility emshttp.TestCert
}

func (c *certs) each() map[string]*emshttp.TestCert {
	return map[string]*emshttp.TestCert{"sauti": &c.sauti, "ems-912": &c.desk, "facility": &c.facility}
}

func newCerts() (*certs, error) {
	ca, err := emshttp.NewTestCA()
	if err != nil {
		return nil, err
	}
	c := &certs{pool: ca.Pool(), ca: ca.PEM()}
	for name, cert := range c.each() {
		if *cert, err = ca.Issue(name + " TEST"); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// keptCerts gives the certificates that an earlier sandbox left in dir, so that
// a partner's client keeps working, or new ones if they are not good for an hour.
func keptCerts(dir string) (*certs, error) {
	c := &certs{pool: x509.NewCertPool()}
	var err error
	if c.ca, err = os.ReadFile(filepath.Join(dir, "ca.pem")); err != nil || !c.pool.AppendCertsFromPEM(c.ca) {
		return newCerts()
	}
	for name, cert := range c.each() {
		pair, errCert := os.ReadFile(filepath.Join(dir, name+".pem"))
		key, errKey := os.ReadFile(filepath.Join(dir, name+"-key.pem"))
		if errCert != nil || errKey != nil {
			return newCerts()
		}
		if *cert, err = emshttp.ParseTestCert(pair, key); err != nil || time.Until(cert.TLS.Leaf.NotAfter) < time.Hour {
			return newCerts()
		}
		if _, err := cert.TLS.Leaf.Verify(x509.VerifyOptions{Roots: c.pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
			return newCerts()
		}
	}
	return c, nil
}

func (c *certs) write(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	files := map[string][]byte{"ca.pem": c.ca}
	for name, cert := range c.each() {
		files[name+".pem"], files[name+"-key.pem"] = cert.CertPEM, cert.KeyPEM
	}
	for name, data := range files {
		if err := writeOwn(dir, name, data); err != nil {
			return err
		}
	}
	return nil
}

// writeOwn puts data in a file that only this user can read. It replaces a
// file that is there, because the old one may be readable by others.
func writeOwn(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// quoted makes a path one word for the shell.
func quoted(parts ...string) string {
	return "'" + strings.ReplaceAll(filepath.Join(parts...), "'", `'\''`) + "'"
}

// client is the TLS side of one partner, or of Sauti when it calls a partner.
func (c *certs) client(cert emshttp.TestCert) *tls.Config {
	return &tls.Config{RootCAs: c.pool, Certificates: []tls.Certificate{cert.TLS}, MinVersion: tls.VersionTLS13}
}

// lab is Sauti's side of the contract on loopback.
type lab struct {
	url     string
	journal *emslink.Journal
	api     *emshttp.Server
	served  chan error
	srv     *http.Server
}

// loopback refuses an address that others could reach, or that the test
// certificates do not name.
func loopback(addr string) error {
	if host, _, err := net.SplitHostPort(addr); err != nil || (host != "127.0.0.1" && host != "::1") {
		return errors.New("ems-link: the address must be 127.0.0.1 or [::1] with a port, for example 127.0.0.1:7870")
	}
	return nil
}

// labConfig is what a lab serves.
type labConfig struct {
	addr   string
	certs  *certs
	places func() location.File
	// facilities are those that the facility system serves.
	facilities []string
	journal    *emslink.Journal
	metrics    *metrics.Registry
	log        *slog.Logger
}

// practice is the lab of the sandbox, the desk and the demo: made-up incidents,
// and one system that serves every facility.
func practice(places location.File, addr string, c *certs, log *slog.Logger) labConfig {
	ids := make([]string, len(places.Facilities))
	for i, f := range places.Facilities {
		ids[i] = f.ID
	}
	return labConfig{addr: addr, certs: c, places: func() location.File { return places }, facilities: ids,
		journal: &emslink.Journal{}, metrics: metrics.NewRegistry(), log: log}
}

func start(ctx context.Context, c labConfig) (*lab, error) {
	if err := loopback(c.addr); err != nil {
		return nil, err
	}
	if p := c.places(); len(p.Wards) == 0 || len(p.Landmarks) == 0 || len(p.Facilities) == 0 {
		return nil, errors.New("ems-link: the gazetteer needs a ward, a landmark and a facility")
	}
	l := &lab{journal: c.journal, served: make(chan error, 1)}
	api := &emshttp.Server{Feed: l.journal, Inbox: l.journal, Places: c.places, Log: c.log, Metrics: emshttp.NewMetrics(c.metrics), Read: func(partner, after, next string) {
		if partner == emslink.EMS912().ID {
			l.journal.ReadBy912(after, next)
		}
	}}
	l.api = api
	api.SetPartners(map[string]emslink.Partner{emshttp.Pin(c.certs.desk.TLS.Leaf): emslink.EMS912(),
		emshttp.Pin(c.certs.facility.TLS.Leaf): emslink.Facility("facility-module", c.facilities...)})
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", c.addr)
	if err != nil {
		return nil, err
	}
	l.url = "https://" + ln.Addr().String() + "/ems/v1/messages"
	l.srv = &http.Server{Handler: api.Handler(), TLSConfig: emshttp.TLSConfig(c.certs.sauti.TLS, c.certs.pool), ErrorLog: emshttp.ConnectionLog(c.log),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10}
	go func() { l.served <- l.srv.ServeTLS(ln, "", "") }()
	return l, nil
}

func (l *lab) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.srv.Shutdown(ctx)
}
