package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckProductionVoice(t *testing.T) {
	t.Setenv("SAUTI_ARI_DIAL", "")
	t.Setenv("SAUTI_ARI_CALLER_ID", "")
	t.Setenv("SAUTI_COORDINATOR_DIAL", "")
	t.Setenv("SAUTI_COORDINATOR_BACKUP_DIAL", "")
	t.Setenv("SAUTI_ENV", "production")
	t.Setenv("SAUTI_CONFIG_DIR", "../../config")
	if err := run(slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "SAUTI_ARI_DIAL") {
		t.Fatalf("started without a way to ring anybody: %v", err)
	}
	const free = "0800 123 456"
	dir := t.TempDir()
	placeholder := filepath.Join(dir, "placeholder.yaml")
	if err := os.WriteFile(placeholder, []byte("status: placeholder\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkProductionVoice(free, placeholder, dir); err == nil || !strings.Contains(err.Error(), "SAUTI_ARI_DIAL") {
		t.Fatalf("missing dial: %v", err)
	}
	t.Setenv("SAUTI_ARI_DIAL", "PJSIP/{number}@sauti-trunk")
	t.Setenv("SAUTI_ARI_CALLER_ID", "+256800123456")
	t.Setenv("SAUTI_COORDINATOR_DIAL", "PJSIP/sauti-coordinators")
	t.Setenv("SAUTI_COORDINATOR_BACKUP_DIAL", "PJSIP/sauti-coordinators-backup")
	if err := checkProductionVoice(free, placeholder, dir); err == nil || !strings.Contains(err.Error(), "recorded prompts") {
		t.Fatalf("placeholder catalogue: %v", err)
	}
	recorded := filepath.Join(dir, "recorded.yaml")
	if err := os.WriteFile(recorded, []byte("status: recorded\nsounds: [sauti/en/danger, sauti/lg/danger]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The catalogue says "recorded"; the files must be there (F-62).
	for _, id := range []string{"en", "lg"} {
		if err := os.MkdirAll(filepath.Join(dir, "sauti", id), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	record := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, "sauti", name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record("en/danger.sln16", "audio")
	record("lg/danger.wav", "")
	if err := checkProductionVoice(free, recorded, dir); err == nil || !strings.Contains(err.Error(), "1 of 2") || !strings.Contains(err.Error(), "sauti/lg/danger") {
		t.Fatalf("an empty recording: %v", err)
	}
	record("lg/danger.wav", "audio")
	if err := checkProductionVoice(free, recorded, dir); err != nil {
		t.Fatal(err)
	}
	if err := checkProductionVoice("0800 123 457", recorded, dir); err == nil || !strings.Contains(err.Error(), "front-door.yaml") {
		t.Fatalf("a caller ID that no text names: %v", err)
	}
	t.Setenv("SAUTI_COORDINATOR_BACKUP_DIAL", "PJSIP/sauti-coordinators-backup-placeholder")
	if err := checkProductionVoice(free, recorded, dir); err == nil || !strings.Contains(err.Error(), "BACKUP") {
		t.Fatalf("placeholder backup: %v", err)
	}
}
