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
	"time"

	"sautihealth.com/sauti/internal/emslink"
	"sautihealth.com/sauti/internal/platform/egress"
)

// Client sends messages to a partner that has its own interface.
type Client struct {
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
	reached := false
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { reached = true }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	// A TLS alert is an answer: the partner turned our certificate down.
	if alert, ok := errors.AsType[*net.OpError](err); err != nil && reached && (!ok || alert.Op != "remote error") {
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
	case code >= 500 && code != http.StatusServiceUnavailable: // it may have failed after it kept the message
		return fmt.Errorf("%w: status %d", emslink.ErrUncertain, res.StatusCode)
	}
	return fmt.Errorf("emshttp: the partner answered %d", res.StatusCode)
}
