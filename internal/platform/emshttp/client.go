package emshttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"uuid"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/platform/egress"
)

// Client sends messages to a partner that has its own interface.
type Client struct {
	// Out hears that a message is about to go out, before the partner can have
	// it. Optional.
	Out func(message uuid.UUID)

	url  string
	http *http.Client
}

// NewClient refuses an address that is not HTTPS or whose host is not in allow.
// conf holds Sauti's client certificate and the partner's certificate authority.
// pin is the Pin of the partner's server certificate: the authority alone would
// let any of its certificates receive an incident.
func NewClient(address string, allow []string, conf *tls.Config, pin string) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("emshttp: the partner's address must be an https URL without a user name or a query")
	}
	if conf == nil || len(conf.Certificates) == 0 || conf.RootCAs == nil || conf.InsecureSkipVerify || pin == "" {
		return nil, errors.New("emshttp: a client certificate, the partner's certificate authority and the pin of its server are required")
	}
	conf = conf.Clone()
	conf.MinVersion = tls.VersionTLS13
	conf.VerifyConnection = func(c tls.ConnectionState) error {
		if len(c.PeerCertificates) == 0 || Pin(c.PeerCertificates[0]) != pin {
			return errors.New("emshttp: the server does not hold the agreed certificate")
		}
		return nil
	}
	c := egress.NewClientWithTransport(allow, 10*time.Second, &http.Transport{TLSClientConfig: conf, ForceAttemptHTTP2: true, IdleConnTimeout: time.Minute})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{url: u.String(), http: c}, nil
}

// deniesUs reports whether the partner's TLS turned our certificate down, which
// happens before it reads a message. No other TLS alert says that.
func deniesUs(err error) bool {
	alert, ok := errors.AsType[*net.OpError](err)
	return ok && alert.Op == "remote error" && (strings.Contains(alert.Err.Error(), "certificate") || strings.Contains(alert.Err.Error(), "access denied"))
}

// refusesOne reports whether a status is about this one message. The others are
// about the link or the partner's access.
func refusesOne(status int) bool {
	return slices.Contains([]int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusGone,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity}, status)
}

// Send implements emslink.Sender. Any 2xx means that the partner holds the
// message. An answer about this one message is an emslink.ErrRefused, so that
// it does not hold up the next emergency. Everything else is about the link or
// the partner's access: it is temporary, and the same message is sent again. It
// is an emslink.ErrUncertain if the partner was reached and may have the message.
func (c *Client) Send(ctx context.Context, m emslink.Message) error {
	data, err := emslink.Encode(m)
	if err != nil {
		return fmt.Errorf("%w: %w", emslink.ErrRefused, err)
	}
	// An old connection may turn out to be closed before anything is written.
	// Then the message goes to a new one, and only that one counts.
	var reached atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { reached.Store(false) },
		GotConn: func(httptrace.GotConnInfo) {
			reached.Store(true)
			if c.Out != nil {
				c.Out(m.ID)
			}
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil && reached.Load() && !deniesUs(err) {
		return fmt.Errorf("%w: %w", emslink.ErrUncertain, err)
	}
	if err != nil {
		return fmt.Errorf("emshttp: sending: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxBody))
	switch code := res.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case refusesOne(code):
		return fmt.Errorf("%w: status %d", emslink.ErrRefused, res.StatusCode)
	case code >= 300 && code < 500 && code != http.StatusSeeOther: // it did not take the message
		return fmt.Errorf("emshttp: the partner answered %d", res.StatusCode)
	}
	return fmt.Errorf("%w: status %d", emslink.ErrUncertain, res.StatusCode)
}
