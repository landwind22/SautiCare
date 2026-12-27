package logging

import (
	"bytes"
	"errors"
	"fmt"
	stdlog "log"
	"log/slog"
	"strings"
	"testing"
)

func newLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(NewHandler(buf, slog.LevelDebug))
}

// Driver and library errors can echo bound parameters; the handler must
// scrub number-like sequences inside error values before they are written.
func TestRedactionMasksPhoneInsideErrorValues(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	log.Error("insert failed", "err", fmt.Errorf("pgx: value 0772123456 violates check"))
	log.Error("wrapped", "err", fmt.Errorf("outer: %w", errors.New("dial +256 772 123 456 refused")))
	log.Info("free text", "msg2", "caller said 256772123456 twice")
	out := buf.String()
	for _, leak := range []string{"772123456", "772 123 456"} {
		if strings.Contains(out, leak) {
			t.Fatalf("log leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "[redacted-number]") {
		t.Fatalf("expected redaction marker in:\n%s", out)
	}
}

func TestRedactionMasksDeniedKeys(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	log.Info("x", "phone", "abc", "msisdn", "def", "phoneNumber", "ghi", "caller", "jkl", "name", "Nakato")
	out := buf.String()
	for _, leak := range []string{"abc", "def", "ghi", "jkl", "Nakato"} {
		if strings.Contains(out, leak) {
			t.Fatalf("denied key value %q leaked:\n%s", leak, out)
		}
	}
}

// The handler must not damage ordinary attributes: services log incident
// UUIDs (never phone numbers or the 10-digit reference) for correlation.
func TestRedactionKeepsNonNumericAttrs(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	log.Info("relay", "incident_id", "0195f3a2-7c1e-7d4b-9a10-2b3c4d5e6f70", "count", 42)
	out := buf.String()
	if !strings.Contains(out, "0195f3a2-7c1e-7d4b-9a10-2b3c4d5e6f70") || !strings.Contains(out, `"count":42`) {
		t.Fatalf("handler damaged ordinary attributes:\n%s", out)
	}
}

// CodeRabbit PR #2: an identifier logged as an integral float, or an email
// address, must not reach the output.
func TestRedactionCoversFloatsAndEmail(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	log.Info("x", "msisdn_as_float", 256772123456.0, "ratio", 0.25, "email", "alice@example.org")
	log.Info("inline", "detail", "contact alice@example.org now")
	out := buf.String()
	for _, leak := range []string{"256772123456", "2.56772123456e+11", "alice@example.org"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, `"ratio":0.25`) {
		t.Fatalf("ordinary float damaged:\n%s", out)
	}
}

func TestContextHandlerAddsCorrelationIDs(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	ctx := WithIDs(t.Context(), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	log.InfoContext(ctx, "handled", "incident_id", "0195f3a2-7c1e-7d4b-9a10-2b3c4d5e6f70")
	out := buf.String()
	for _, want := range []string{`"trace_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`, `"span_id":"bbbbbbbbbbbbbbbb"`, `"request_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in:\n%s", want, out)
		}
	}
}

// Lines from code that has no logger of its own, net/http's included, go
// through the same redaction.
func TestSetupRedactsTheDefaultLoggers(t *testing.T) {
	prev, out, flags := slog.Default(), stdlog.Writer(), stdlog.Flags()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
	})
	var buf bytes.Buffer
	Setup(&buf)
	slog.Info("caller 0772123456")
	stdlog.Print("http: 0772123456")
	if got := buf.String(); strings.Contains(got, "772123456") || strings.Count(got, redactedNumber) != 2 {
		t.Fatalf("default loggers wrote:\n%s", got)
	}
}

// A trace ID stays searchable even when its hex has a long run of digits.
// Anything else under those keys is masked like any other value.
func TestCorrelationIDsAreNotMasked(t *testing.T) {
	var buf bytes.Buffer
	trace, span := "63b1a123456789136d91fcd6eefb3f75", "dc766529598c0897"
	newLogger(&buf).InfoContext(WithIDs(t.Context(), trace, span, "call 0772123456"), "x")
	got := buf.String()
	if !strings.Contains(got, trace) || !strings.Contains(got, span) || strings.Contains(got, "772123456") {
		t.Fatal(got)
	}
}

// ADR-0068: a call and a row ID are read whole, so that a coordinator's ticket,
// Asterisk's own log and Sauti's can be matched. A phone number is masked
// wherever it stands, also as part of a channel name.
func TestCallsAndRowIDsStayReadable(t *testing.T) {
	const row = "01938274-1234-7000-8123-456789012345"
	var buf bytes.Buffer
	log := newLogger(&buf)
	for _, id := range []string{"1798380000.42", "sauti-1798380000.42", "sauti_a-1798380000.7"} {
		buf.Reset()
		log.Info("x", "call", id, "channel", id)
		if got := buf.String(); strings.Count(got, `"`+id+`"`) != 2 {
			t.Errorf("%s was masked: %s", id, got)
		}
	}
	buf.Reset()
	log.Error("bridge call "+row, "incident", row, "err", errors.New("incident "+row+": gone"))
	if got := buf.String(); strings.Count(got, row) != 3 {
		t.Errorf("a row ID was masked: %s", got)
	}
	buf.Reset()
	for _, v := range []string{"256772123456", "0772123456", "PJSIP/256772123456-00000001", "+256772123456", "0772 123 456",
		"1772123456", "sauti-256772123456.1", "1798380000.42 0772123456", row + " 0772123456"} {
		log.Info("x", "call", v, "channel", v)
	}
	log.Info("x", "from", "1798380000.42", "incident", "0772123456-1234-7000-8123")
	for _, digits := range []string{"772123456", "772 123 456", "1798380000"} {
		if strings.Contains(buf.String(), digits) {
			t.Errorf("%s reached the log:\n%s", digits, buf.String())
		}
	}
}
