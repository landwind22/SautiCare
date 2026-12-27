// Package logging provides the structured log handler every Sauti process
// uses. It is the in-process layer of the two-layer "no PII in telemetry"
// control (spec §7.7); the OpenTelemetry collector masks again before storage.
package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"regexp"
	"strings"
)

const (
	redactedNumber = "[redacted-number]"
	redactedValue  = "[redacted]"
	// minDigits is the shortest digit run treated as a possible phone number:
	// a Ugandan national number without its trunk 0 has 9 digits.
	minDigits = 9
)

// numberRun matches a run of digits optionally separated by spaces or
// hyphens, with an optional leading '+'. Runs are redacted only when they
// contain at least minDigits digits. Its first form is one of Sauti's own row
// IDs (a version 7 UUID), whose digits and hyphens can look like such a run
// and which a log reader needs whole.
var numberRun = regexp.MustCompile(rowID + `|\+?\d[\d \-]*\d`)

const rowID = `\b[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b`

var isRowID = regexp.MustCompile(`^` + rowID + `$`)

// callID is an Asterisk unique ID: an optional system name, the time in
// seconds and a counter, as in sauti-1798380000.42. Under a call or channel key
// it is kept, so that one call's lines can be found; nine or more digits
// anywhere else, and any other value under these keys, are still masked. A
// phone number never has the full stop.
var (
	callKeys = map[string]bool{"call": true, "channel": true}
	callID   = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z_]{0,31}-)?1[0-9]{9}\.[0-9]{1,8}$`)
)

var deniedKeys = map[string]bool{
	"phone": true, "msisdn": true, "phonenumber": true, "phone_number": true,
	"caller": true, "callback": true, "name": true, "full_name": true,
	"email": true, "e_mail": true, "mail": true,
}

// correlationKeys hold W3C trace and span IDs, whose random hex can contain a
// long run of digits.
var correlationKeys = map[string]bool{"trace_id": true, "span_id": true, "request_id": true}

var hexID = regexp.MustCompile(`^(?:[0-9a-f]{16}|[0-9a-f]{32})$`)

const redactedEmail = "[redacted-email]"

var emailAddr = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// NewHandler returns a JSON slog handler that redacts number-like runs in
// messages, string values, error values and nested structures, and blanks
// values of keys that name personal data. Records logged with a context that
// carries correlation IDs include trace_id, span_id and request_id.
func NewHandler(w io.Writer, level slog.Leveler) slog.Handler {
	return contextHandler{slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: replaceAttr,
	})}
}

// Setup returns a process's logger and makes it the default, so that lines
// from packages without a logger of their own, net/http's errors included,
// are redacted too.
func Setup(w io.Writer) *slog.Logger {
	log := slog.New(NewHandler(w, slog.LevelInfo))
	slog.SetDefault(log)
	return log
}

// RedactString masks every digit run of minDigits or more digits.
func RedactString(s string) string {
	s = emailAddr.ReplaceAllString(s, redactedEmail)
	return numberRun.ReplaceAllStringFunc(s, func(m string) string {
		if isRowID.MatchString(m) {
			return m
		}
		n := 0
		for i := range len(m) {
			if m[i] >= '0' && m[i] <= '9' {
				n++
			}
		}
		if n >= minDigits {
			return redactedNumber
		}
		return m
	})
}

func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return a
	}
	if correlationKeys[a.Key] && hexID.MatchString(a.Value.String()) {
		return a // a masked ID cannot be searched for
	}
	if callKeys[a.Key] && a.Value.Kind() == slog.KindString && callID.MatchString(a.Value.String()) {
		return a
	}
	if deniedKeys[strings.ToLower(a.Key)] {
		return slog.String(a.Key, redactedValue)
	}
	v := a.Value
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, RedactString(v.String()))
	case slog.KindInt64:
		if digitCount(v.Int64()) >= minDigits {
			return slog.String(a.Key, redactedNumber)
		}
	case slog.KindUint64:
		if digitCountU(v.Uint64()) >= minDigits {
			return slog.String(a.Key, redactedNumber)
		}
	case slog.KindFloat64:
		// An identifier logged as an integral float (e.g. 256772123456.0).
		if f := v.Float64(); f == math.Trunc(f) && math.Abs(f) < 1e18 &&
			digitCountU(uint64(math.Abs(f))) >= minDigits {
			return slog.String(a.Key, redactedNumber)
		}
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, RedactString(err.Error()))
		}
		return slog.Any(a.Key, redactAny(v.Any()))
	}
	return a
}

func digitCount(n int64) int {
	if n == math.MinInt64 {
		return 19
	}
	if n < 0 {
		n = -n
	}
	return digitCountU(uint64(n)) //nolint:gosec // n is non-negative here
}

func digitCountU(n uint64) int {
	c := 1
	for n >= 10 {
		n /= 10
		c++
	}
	return c
}

// redactAny round-trips an arbitrary value through JSON, redacting strings
// and long numbers structurally so the emitted JSON stays valid.
func redactAny(x any) json.RawMessage {
	raw, err := json.Marshal(x)
	if err != nil {
		s, _ := json.Marshal(RedactString(fmt.Sprint(x)))
		return s
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		s, _ := json.Marshal(redactedValue)
		return s
	}
	out, err := json.Marshal(walk(tree, ""))
	if err != nil {
		s, _ := json.Marshal(redactedValue)
		return s
	}
	return out
}

func walk(n any, key string) any {
	if deniedKeys[strings.ToLower(key)] {
		return redactedValue
	}
	switch t := n.(type) {
	case string:
		return RedactString(t)
	case json.Number:
		if len(strings.TrimLeft(t.String(), "-")) >= minDigits && !strings.ContainsAny(t.String(), ".eE") {
			return redactedNumber
		}
		return t
	case map[string]any:
		for k, v := range t {
			t[k] = walk(v, k)
		}
		return t
	case []any:
		for i, v := range t {
			t[i] = walk(v, "")
		}
		return t
	default:
		return t
	}
}
