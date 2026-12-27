package africastalking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/pii"
	"sautihealth.com/sauti/internal/platform/egress"
)

// SMS through Africa's Talking's messaging API (POST /version1/messaging,
// form username, to, message, from; API key in the apiKey header). The
// response's per-recipient statusCode says whether Africa's Talking took
// the message: 100 Processed, 101 Sent (handed to the operator), 102
// Queued. Delivery to the handset comes later as a delivery report.

// ErrSMSRejected reports a message the provider refused: nothing was sent.
// It covers an HTTP 4xx (the request refused, usually the credentials) other
// than ErrSMSThrottled's, and
// the per-recipient statusCodes 401-409 (401 RiskHold, 402 InvalidSenderId,
// 403 InvalidPhoneNumber, 404 UnsupportedNumberType, 405
// InsufficientBalance, 406 UserInBlacklist, 407 CouldNotRoute, 409
// DoNotDisturbRejection) and 502 RejectedByGateway. Any other error,
// per-recipient 500 and 501 included, is an unknown outcome
// (docs/runbooks/sms-gateway-down.md).
var ErrSMSRejected = fmt.Errorf("africastalking: SMS rejected by the provider: %w", dispatch.ErrRejected)

// ErrSMSThrottled reports a message that the provider was too busy to take,
// twice (HTTP 408 or 429, F-22). Nothing is wrong with the message, so it is
// not ErrSMSRejected: it settles unknown, and the next rung covers it.
var ErrSMSThrottled = errors.New("africastalking: SMS not taken: the provider is too busy")

// How long Send waits before its one retry of a throttled message, and the
// least time the provider then needs to answer.
const (
	throttleWait    = 500 * time.Millisecond // without a Retry-After
	maxThrottleWait = 2 * time.Second
	minAnswerTime   = time.Second
)

// SMSConfig configures the SMS client.
type SMSConfig struct {
	BaseURL  string       // https://api.africastalking.com (sandbox: https://api.sandbox.africastalking.com)
	Username string       // the Africa's Talking application username
	APIKey   string       // secret: OpenBao in production
	SenderID string       // optional alphanumeric sender ID (≤ 11 characters)
	HTTP     *http.Client // the egress-guarded client
}

// SMSClient sends one SMS at a time.
type SMSClient struct {
	endpoint string
	c        SMSConfig
}

var senderID = regexp.MustCompile(`^[A-Za-z0-9]{1,11}$`)

// NewSMSClient validates the configuration.
func NewSMSClient(c SMSConfig) (*SMSClient, error) {
	if _, err := egress.BaseURL(c.BaseURL); err != nil {
		return nil, fmt.Errorf("africastalking: SMS: %w", err)
	}
	switch {
	case c.Username == "" || c.APIKey == "":
		return nil, errors.New("africastalking: SMS needs a username and an API key")
	case c.HTTP == nil:
		return nil, errors.New("africastalking: SMS needs the egress-guarded HTTP client")
	case c.SenderID != "" && !senderID.MatchString(c.SenderID):
		return nil, errors.New("africastalking: sender ID must be 1-11 letters or digits")
	}
	return &SMSClient{endpoint: strings.TrimRight(c.BaseURL, "/") + "/version1/messaging", c: c}, nil
}

type smsResponse struct {
	SMSMessageData struct {
		Recipients []struct {
			StatusCode int    `json:"statusCode"`
			Status     string `json:"status"`
			MessageID  string `json:"messageId"`
		} `json:"Recipients"`
	} `json:"SMSMessageData"`
}

// TestOnly refuses a client that would reach real phones. Outside production
// the wording is a placeholder, and the numbers may be anybody's (F-63).
// Africa's Talking's sandbox and a fake on this machine reach nobody.
func (s *SMSClient) TestOnly() error {
	u, err := url.Parse(s.c.BaseURL)
	if err != nil {
		return err
	}
	if egress.Loopback(u) || u.Hostname() == SandboxHost && s.c.Username == SandboxUser {
		return nil
	}
	return fmt.Errorf("africastalking: outside production, SMS goes only to %s as user %q: this would text real people", SandboxHost, SandboxUser)
}

// Africa's Talking's sandbox delivers to its own simulator only.
const (
	SandboxHost = "api.sandbox.africastalking.com"
	SandboxUser = "sandbox"
)

// Send sends text to one number and returns the provider's message ID,
// which delivery reports carry. Errors never contain the number or key.
//
// A throttled message is sent once more, if ctx leaves the time. Nothing else
// is: a 429 refuses the request and a 408 says that it never arrived whole
// (RFC 6585 section 4, RFC 9110 section 15.5.9), but after any other failure
// the message may be on its way.
func (s *SMSClient) Send(ctx context.Context, to pii.Phone, text string) (string, error) {
	if to.IsZero() {
		return "", fmt.Errorf("%w: no number", ErrSMSRejected)
	}
	form := url.Values{"username": {s.c.Username}, "to": {to.E164()}, "message": {text}}
	if s.c.SenderID != "" {
		form.Set("from", s.c.SenderID)
	}
	id, wait, err := s.post(ctx, form)
	if !errors.Is(err, ErrSMSThrottled) {
		return id, err
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait+minAnswerTime {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", err
	case <-time.After(wait):
	}
	id, _, err = s.post(ctx, form)
	return id, err
}

// post makes one request. With ErrSMSThrottled it also returns how long to wait
// before the next one.
func (s *SMSClient) post(ctx context.Context, form url.Values) (id string, wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, errors.New("africastalking: SMS request could not be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("apiKey", s.c.APIKey)
	resp, err := s.c.HTTP.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("africastalking: SMS outcome unknown: %w", redactURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
		return "", retryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("%w: HTTP %d", ErrSMSThrottled, resp.StatusCode)
	}
	id, err = result(resp)
	return id, 0, err
}

// retryAfter reads a Retry-After header, in seconds or as a date.
func retryAfter(h string) time.Duration {
	wait := throttleWait
	if n, err := strconv.Atoi(h); err == nil {
		wait = time.Duration(min(max(n, 0), 60)) * time.Second
	} else if at, err := http.ParseTime(h); err == nil {
		wait = time.Until(at)
	}
	return min(max(wait, 0), maxThrottleWait)
}

// result reads the provider's answer to one message.
func result(resp *http.Response) (string, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", errors.New("africastalking: SMS outcome unknown: reading the response failed")
	}
	switch {
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		return "", fmt.Errorf("%w: HTTP %d", ErrSMSRejected, resp.StatusCode)
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return "", fmt.Errorf("africastalking: SMS outcome unknown: HTTP %d", resp.StatusCode)
	}
	var r smsResponse
	if err := json.Unmarshal(body, &r); err != nil || len(r.SMSMessageData.Recipients) != 1 {
		return "", errors.New("africastalking: SMS outcome unknown: unexpected response")
	}
	rc := r.SMSMessageData.Recipients[0]
	switch {
	case rc.StatusCode >= 100 && rc.StatusCode <= 102 && rc.MessageID != "" && rc.MessageID != "None":
		return rc.MessageID, nil
	case (rc.StatusCode >= 401 && rc.StatusCode <= 409) || rc.StatusCode == 502:
		return "", fmt.Errorf("%w: status %d %s", ErrSMSRejected, rc.StatusCode, codeOnly(rc.Status))
	default:
		return "", fmt.Errorf("africastalking: SMS outcome unknown: status %d %s", rc.StatusCode, codeOnly(rc.Status))
	}
}

var statusWord = regexp.MustCompile(`^[A-Za-z]{1,40}$`)

// codeOnly keeps a provider status word, nothing else (it reaches logs).
func codeOnly(s string) string {
	if statusWord.MatchString(s) {
		return s
	}
	return "?"
}

// redactURL drops the request URL from a transport error (it carries no
// secret today, but the form never reaches it and neither must anything else).
func redactURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
