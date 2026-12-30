package dsr

import (
	"strings"
	"testing"
	"time"
)

func TestDSRClockAndTransitions(t *testing.T) {
	received := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	due := DueAt(received)
	if !due.Equal(time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("DueAt = %v", due)
	}
	if IsOverdue(StatusReceived, due, due.Add(-time.Second)) {
		t.Fatal("reported overdue before deadline")
	}
	if !IsOverdue(StatusReceived, due, due.Add(time.Second)) {
		t.Fatal("missed overdue open request")
	}
	if IsOverdue(StatusCompleted, due, due.Add(time.Hour)) {
		t.Fatal("completed request flagged overdue")
	}
	if !CanAdvance(StatusReceived, StatusVerifying) || !CanAdvance(StatusInProgress, StatusCompleted) {
		t.Fatal("valid DSR transition rejected")
	}
	if CanAdvance(StatusCompleted, StatusInProgress) || CanAdvance(StatusRejected, StatusVerifying) {
		t.Fatal("terminal DSR transition accepted")
	}
	if err := ValidateCreate(TypeWithdrawal, "study-abc123"); err != nil {
		t.Fatalf("valid DSR create failed: %v", err)
	}
	if err := ValidateCreate(TypeReconsideration, "study-abc123"); err != nil {
		t.Fatalf("reconsideration DSR create failed: %v", err)
	}
	if err := ValidateCreate(TypeAccess, "bad ref with spaces!"); err == nil {
		t.Fatal("unsafe subject_ref accepted")
	}
}

// A telephone number is personal data that names the person. The refusal does not
// repeat it, because errors are logged.
func TestAReferenceIsNotATelephoneNumber(t *testing.T) {
	for _, ref := range []string{"0772123456", "772123456", "+256772123456", "256-772-123-456", "0772.123.456", "0772 123 456", "S_0772_123_456",
		"0772123456ab4c3d8e9f0123456789a", "0772-123456", "0772:123:456", "0772:.-_123/456"} {
		if err := ValidateCreate(TypeAccess, ref); err == nil || !strings.Contains(err.Error(), "telephone number") || strings.Contains(err.Error(), "772") {
			t.Errorf("%q: %v, want a refusal that names the rule and not the number", ref, err)
		}
	}
	for _, ref := range []string{"SUBJ-2026-001", "study-abc123", "S-12345678",
		"0772123456ab4c3d8e9f0123456789ab", "0772123456ab4c3d8e9f0123456789ab0772123456ab4c3d8e9f0123456789ab", // hashes
		"07721234-5678-4abc-9def-0123456789AB"} {
		if err := ValidateCreate(TypeAccess, ref); err != nil {
			t.Errorf("%q: %v", ref, err)
		}
	}
}

// A refused reference may be a name, and the refusal is logged and shown.
func TestARefusedReferenceIsNotRepeated(t *testing.T) {
	for _, ref := range []string{"Nakato Sarah", "", "-x", strings.Repeat("a", 65)} {
		if err := ValidateCreate(TypeAccess, ref); err == nil || (ref != "" && strings.Contains(err.Error(), ref)) {
			t.Errorf("%q: %v, want a refusal without the value", ref, err)
		}
	}
}

func TestBreachTimersAndProgression(t *testing.T) {
	at := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	timers := ComputeBreachTimers(at)
	if !timers.DueImmediate.Equal(at) || timers.Due24h.Sub(at) != 24*time.Hour ||
		timers.Due48h.Sub(at) != 48*time.Hour ||
		timers.Due72h.Sub(at) != 72*time.Hour ||
		timers.Due7d.Sub(at) != 7*24*time.Hour {
		t.Fatalf("timers = %+v", timers)
	}
	if !CanAdvanceBreach(BreachOpen, BreachContained) || !CanAdvanceBreach(BreachContained, BreachNotifiedAuthority) {
		t.Fatal("valid breach transition rejected")
	}
	if CanAdvanceBreach(BreachNotifiedAuthority, BreachContained) || CanAdvanceBreach(BreachClosed, BreachOpen) {
		t.Fatal("backward or post-close breach transition accepted")
	}
	if err := ValidateBreachTransition(BreachContained, BreachNotifiedAuthority, "", DirectiveUnset); err == nil {
		t.Fatal("expected missing pdpo_form7_ref rejection")
	}
	if err := ValidateBreachTransition(BreachContained, BreachClosed, "PDPO-F7-1", DirectiveNoNotify); err == nil {
		t.Fatal("expected rejection when closing before notifying authority")
	}
	if err := ValidateBreachTransition(BreachOpen, BreachNotifiedSubjects, "PDPO-F7-1", DirectiveNotify); err == nil {
		t.Fatal("expected rejection when notifying subjects before notifying authority")
	}
	if err := ValidateBreachTransition(BreachNotifiedSubjects, BreachClosed, "PDPO-F7-1", DirectiveNoNotify); err == nil {
		t.Fatal("expected rejection when setting directed_no_notify after notifying subjects")
	}
	if err := ValidateBreachTransition(BreachNotifiedAuthority, BreachClosed, "PDPO-F7-1", DirectiveNotify); err == nil {
		t.Fatal("expected rejection when closing directly from notified_authority without directed_no_notify")
	}
	if err := ValidateBreachTransition(BreachNotifiedAuthority, BreachClosed, "PDPO-F7-1", DirectiveNoNotify); err != nil {
		t.Fatalf("expected valid PDPO no-notify direct closure, got %v", err)
	}
}
