package emshttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
func NewClient(address string, allow []string, conf *tls.Config) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("emshttp: the partner's address must be an https URL without a user name")
	}
	if conf == nil || len(conf.Certificates) == 0 {
		return nil, fmt.Errorf("emshttp: a client certificate is required")
	}
	conf = conf.Clone()
	conf.MinVersion = tls.VersionTLS13
	c := egress.NewClientWithTransport(allow, 10*time.Second, &http.Transport{TLSClientConfig: conf, ForceAttemptHTTP2: true, IdleConnTimeout: time.Minute})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{url: u.String(), http: c}, nil
}

// Send implements emslink.Sender. 200 and 201 mean that the partner holds the
// message. An answer that will not change is an emslink.ErrRefused. Everything
// else is temporary, and the same message is sent again later.
func (c *Client) Send(ctx context.Context, m emslink.Message) error {
	data, err := emslink.Encode(m)
	if err != nil {
		return fmt.Errorf("%w: %w", emslink.ErrRefused, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("emshttp: sending: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxBody))
	switch res.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return nil
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: status %d", emslink.ErrRefused, res.StatusCode)
	}
	return fmt.Errorf("emshttp: the partner answered %d", res.StatusCode)
}
