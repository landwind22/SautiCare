package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRefusesDevAuthInProduction(t *testing.T) {
	t.Setenv("SAUTI_ENV", "production")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	t.Setenv("SAUTI_CONSOLE_DEV_AUTH", "true")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := run(log)
	if err == nil || !strings.Contains(err.Error(), "SAUTI_CONSOLE_DEV_AUTH") {
		t.Fatalf("expected production dev-auth refusal, got %v", err)
	}
}

func TestRunRefusesTheDraftLinkWith912InProduction(t *testing.T) {
	t.Setenv("SAUTI_ENV", "production")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	t.Setenv("SAUTI_CONSOLE_DEV_AUTH", "false")
	t.Setenv("SAUTI_EMS_ANSWERS_URL", "http://127.0.0.1:7872/answers")
	err := run(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "SAUTI_EMS_ANSWERS_URL") {
		t.Fatalf("expected a refusal of the draft link, got %v", err)
	}
}

// ADR-0073: a case is sealed with intake's keys, which production does not have.
func TestRunRefusesToEnterCasesInProduction(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../config")); err != nil {
		t.Fatal(err)
	}
	flags := filepath.Join(dir, "gated", "flags.yaml")
	b, err := os.ReadFile(flags)
	if err != nil {
		t.Fatal(err)
	}
	on := strings.Replace(string(b), "ems_phoned_cases: false", "ems_phoned_cases: true", 1)
	if err := os.WriteFile(flags, []byte(on), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAUTI_ENV", "production")
	t.Setenv("SAUTI_CONFIG_DIR", dir)
	t.Setenv("SAUTI_CONSOLE_DEV_AUTH", "false")
	err = run(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "ems_phoned_cases") {
		t.Fatalf("expected a refusal, got %v", err)
	}
}

// F-65: a sign-in service that a network could listen to is refused at start,
// not when the first coordinator signs in.
func TestRunRefusesAnIssuerInClearOnAnotherMachine(t *testing.T) {
	t.Setenv("SAUTI_ENV", "dev")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	t.Setenv("SAUTI_OIDC_ISSUER", "http://idp.example.ug/realms/sauti")
	t.Setenv("SAUTI_OIDC_CLIENT_ID", "sauti-console")
	t.Setenv("SAUTI_OIDC_REDIRECT_URI", "http://127.0.0.1:8081/auth/callback")
	err := run(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err == nil || !strings.Contains(err.Error(), "SAUTI_OIDC_ISSUER") {
		t.Fatalf("started: %v", err)
	}
}

func TestRunRefusesProductionWhileProtocolPending(t *testing.T) {
	t.Setenv("SAUTI_ENV", "production")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	t.Setenv("SAUTI_CONSOLE_DEV_AUTH", "false")
	t.Setenv("SAUTI_EMS_ANSWERS_URL", "")
	t.Setenv("SAUTI_OIDC_ISSUER", "https://idp.example.ug/realms/sauti")
	t.Setenv("SAUTI_OIDC_CLIENT_ID", "sauti-console")
	t.Setenv("SAUTI_OIDC_CLIENT_SECRET", "not-a-real-secret")
	t.Setenv("SAUTI_OIDC_REDIRECT_URI", "https://console.example.ug/auth/callback")
	t.Setenv("SAUTI_OPENBAO_ADDR", "https://openbao.sauti.ug:8200")
	t.Setenv("SAUTI_OPENBAO_TOKEN", "s.lab-not-a-real-token")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := run(log)
	if err == nil || !strings.Contains(err.Error(), "protocol_status") {
		t.Fatalf("expected pending protocol refusal, got %v", err)
	}
}
