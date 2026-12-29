package consoleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"

	"sautihealth.com/sauti/internal/financing"
	v1 "sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1"
	"sautihealth.com/sauti/internal/platform/consoleapi/gen/sauti/v1/sautiv1connect"
	"sautihealth.com/sauti/internal/platform/logging"
	"sautihealth.com/sauti/internal/platform/metrics"
	"sautihealth.com/sauti/internal/platform/oidc"
	"sautihealth.com/sauti/internal/reporting"
)

// failingStore answers an acknowledgement with err, or waits until the caller
// has gone if it has none.
type failingStore struct {
	*fakeStore
	err     error
	waiting chan struct{}
}

func (s *failingStore) ConsoleAcknowledgeEscalation(ctx context.Context, _ uuid.UUID, _ int64, _ uuid.UUID) error {
	if s.err != nil {
		return s.err
	}
	s.waiting <- struct{}{}
	<-ctx.Done()
	return errors.New("canceling statement due to user request")
}

type failingReporting struct{ err error }

func (f failingReporting) ReportingFacts(context.Context, time.Time, time.Time) ([]reporting.IncidentRecord, []reporting.ControlEvent, error) {
	return nil, nil, f.err
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The browser reads that something failed. Whoever is on call reads what, in
// which call and for which request, without a caller's number.
func TestAnUnexpectedFailureIsInTheLog(t *testing.T) {
	var logged lockedBuffer
	st := &failingStore{fakeStore: newFakeStore(), err: errors.New("permission denied for function acknowledge_escalation: +256772111222")}
	reg := metrics.NewRegistry()
	srv := devServer(t, ServerConfig{Store: st, Metrics: reg, Logger: slog.New(logging.NewHandler(&logged, slog.LevelInfo))})
	cl := clientOf(srv, loginCookie(t, srv.URL, "coordinator"))

	ctx, info := connect.NewClientContext(context.Background())
	_, err := cl.AcknowledgeEscalation(ctx, &v1.AcknowledgeEscalationRequest{IncidentId: st.incID.String(), Seq: 1})
	if connect.CodeOf(err) != connect.CodeInternal || strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("the browser is told %v", err)
	}
	var line struct {
		Msg, Procedure, Err string
		RequestID           string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(logged.String()), &line); err != nil {
		t.Fatalf("want one line in the log, got %q: %v", logged.String(), err)
	}
	if !strings.Contains(line.Err, "permission denied for function") || strings.Contains(line.Err, "256772111222") ||
		line.Procedure != sautiv1connect.ConsoleServiceAcknowledgeEscalationProcedure {
		t.Errorf("logged %+v", line)
	}
	if id := info.ResponseHeader().Get("X-Request-Id"); id == "" || line.RequestID != id {
		t.Errorf("the log has request %q, and the browser %q", line.RequestID, id)
	}
	if n, _ := reg.Value("sauti_console_rpc_errors_total"); n != 1 {
		t.Errorf("%v failures counted, want 1", n)
	}
}

// A coordinator who closes the page is no fault of the server.
func TestACancelledCallIsNoFailure(t *testing.T) {
	var logged lockedBuffer
	st := &failingStore{fakeStore: newFakeStore(), waiting: make(chan struct{})}
	reg := metrics.NewRegistry()
	m := newConsoleMetrics(reg)
	s := NewService(ServerConfig{Store: st})
	defer s.Close()
	call := authInterceptor(nil, 0, m, slog.New(slog.NewTextHandler(&logged, nil)))(func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		_, err := s.AcknowledgeEscalation(ctx, &v1.AcknowledgeEscalationRequest{IncidentId: st.incID.String(), Seq: 1})
		return err
	})
	ctx, cancel := context.WithCancel(oidc.WithPrincipal(context.Background(), oidc.Principal{StaffID: uuid.NewV7(), Role: oidc.RoleCoordinator}))
	done := make(chan error, 1)
	go func() {
		done <- call(ctx, connect.Spec{Procedure: sautiv1connect.ConsoleServiceAcknowledgeEscalationProcedure}, nil)
	}()
	<-st.waiting
	cancel()
	if err := <-done; connect.CodeOf(err) != connect.CodeCanceled {
		t.Errorf("a call that the browser gave up ends with %v", err)
	}
	if n, _ := reg.Value("sauti_console_rpc_errors_total"); n != 0 || logged.String() != "" {
		t.Errorf("%v failures counted, and the log has %q", n, logged.String())
	}
}

// What the store says goes to the log. The browser is told only what is wrong
// with its own request.
func TestReportErrorsKeepTheStoreToThemselves(t *testing.T) {
	var logged lockedBuffer
	const secret = "failed to connect to `user=op_readonly database=sauti_operational`: 10.0.3.7:5432"
	srv := devServer(t, ServerConfig{Store: newFakeStore(), ReportingStore: failingReporting{errors.New(secret)}, HasCostRates: true,
		CostRates: financing.CostRates{Currency: "UGX", UGXPerUSD: 3700}, Logger: slog.New(slog.NewTextHandler(&logged, nil))})
	c := loginCookie(t, srv.URL, "coordinator")
	cl := clientOf(srv, c)
	ctx := context.Background()
	csv := func(query string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/reports/moh-sp2.csv"+query, nil)
		req.AddCookie(c)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	_, moh := cl.GetMoHReport(ctx, &v1.GetMoHReportRequest{})
	_, costs := cl.GetFinancingSummary(ctx, &v1.GetFinancingSummaryRequest{})
	for call, err := range map[string]error{"GetMoHReport": moh, "GetFinancingSummary": costs} {
		if connect.CodeOf(err) != connect.CodeInternal || strings.Contains(err.Error(), "10.0.3.7") {
			t.Errorf("%s: %v", call, err)
		}
	}
	if status, body := csv(""); status != http.StatusInternalServerError || strings.Contains(body, "10.0.3.7") {
		t.Errorf("the export answers %d %q", status, body)
	}
	if n := strings.Count(logged.String(), "10.0.3.7:5432"); n != 3 {
		t.Errorf("the cause is in the log %d times for three failures:\n%s", n, logged.String())
	}

	_, year := cl.GetMoHReport(ctx, &v1.GetMoHReportRequest{FiscalYear: "2026"})
	_, cell := cl.GetFinancingSummary(ctx, &v1.GetFinancingSummaryRequest{Quarter: "Q9"})
	for want, err := range map[string]error{"invalid fiscal year": year, "invalid quarter": cell} {
		if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if status, body := csv("?fy=2026"); status != http.StatusBadRequest || !strings.Contains(body, "invalid fiscal year") {
		t.Errorf("a wrong year in the export: %d %q", status, body)
	}
}
