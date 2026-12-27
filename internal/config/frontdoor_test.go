package config

import (
	"strings"
	"testing"
	"testing/fstest"
)

// F-34: the code and the number are in one file, and every text that names
// them follows it.
func TestTextsNameWhatPeopleDial(t *testing.T) {
	fs := minimalFS()
	fs["gated/responder.yaml"] = &fstest.MapFile{Data: []byte(strings.Replace(approvedResponder, "Accepted {ref}. Go to {landmark}, {ward}.", "Accepted {ref}. Ring {number}.", 1))}
	b, err := Load(fs)
	if err != nil {
		t.Fatal(err)
	}
	alert, _ := b.SMS.Render(SMSAlert, "lg", SMSValues{Ref: "1", Colour: "RED", Category: "trauma"})
	if !strings.Contains(alert, "Kuba *284*77#") || !strings.Contains(b.Screens.InternalError["en"], "0800 100 200") ||
		b.Responder.Text("accepted", "en") != "Accepted {ref}. Ring 0800 100 200." {
		t.Fatalf("%q, %q, %q", alert, b.Screens.InternalError["en"], b.Responder.Text("accepted", "en"))
	}
	if err := b.ProductionReady(); err != nil {
		t.Fatalf("a real number blocks production: %v", err)
	}
	fs["front-door.yaml"] = &fstest.MapFile{Data: []byte("ussd_code: \"*284*77#\"\nfree_number: 0800-XXX-XXX\n")}
	if b, err = Load(fs); err != nil || b.ProductionReady() == nil {
		t.Fatalf("a placeholder number passed for production: %v", err)
	}
}

// Production needs a real number also when no text names it: the number is on
// posters, and responders ring it.
func TestAPlaceholderNumberThatNoTextNamesBlocksProduction(t *testing.T) {
	fs := minimalFS()
	fs["gated/screens.yaml"] = &fstest.MapFile{Data: []byte("internal_error: {en: \"Try again\", lg: \"Ddamu ogezeeko\"}\n")}
	b, err := Load(fs)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ProductionReady(); err != nil {
		t.Fatalf("a real number blocks production: %v", err)
	}
	fs["front-door.yaml"] = &fstest.MapFile{Data: []byte("ussd_code: \"*284*77#\"\nfree_number: 0800-XXX-XXX\n")}
	if b, err = Load(fs); err != nil {
		t.Fatal(err)
	}
	if err := b.ProductionReady(); err == nil || !strings.Contains(err.Error(), "free_number") {
		t.Fatalf("a placeholder number passed for production: %v", err)
	}
}

// Emergency numbers with a slash between them are no phone number.
func TestEmergencyNumbersMayBeWrittenIntoAText(t *testing.T) {
	for text, ok := range map[string]bool{"Call 999 / 112": true, "Call 999/112/912 now": true, "Call 999 or 112": true,
		"Call 999 / 112 / 0800 100 200": false, "Call 0800/100/200": false, "Call +256/800/100/200": false} {
		fs := minimalFS()
		fs["gated/screens.yaml"] = &fstest.MapFile{Data: []byte("internal_error: {en: \"" + text + "\", lg: \"Kuba {number}\"}\n")}
		if _, err := Load(fs); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
}

// The questions and the visit form name neither today. A text that does later
// is filled in like the others.
func TestTheQuestionsMayNameWhatPeopleDial(t *testing.T) {
	fs := minimalFS()
	for file, c := range map[string][3]string{"gated/tool1.yaml": {approvedTool1, "Q2 en", "Ring {number}"},
		"gated/tool2.yaml": {strings.Replace(approvedTool2, "outcome, lg", "'Kuba {code}', lg", 1), "{en: a,", "{en: '{number}',"}} {
		changed := strings.Replace(c[0], c[1], c[2], 1)
		if changed == c[0] {
			t.Fatalf("%s: the case changes nothing", file)
		}
		fs[file] = &fstest.MapFile{Data: []byte(changed)}
	}
	b, err := Load(fs)
	if err != nil {
		t.Fatal(err)
	}
	if b.Tool1.Danger.Prompt["en"] != "Ring 0800 100 200" || b.Tool2.Outcomes[0].Label["en"] != "0800 100 200" ||
		b.Tool2.Prompt["en"] != "Kuba *284*77#" {
		t.Fatalf("%q, %+v", b.Tool1.Danger.Prompt["en"], b.Tool2)
	}
}

func TestATypedCodeOrNumberIsRefused(t *testing.T) {
	for name, change := range map[string]struct{ file, data, want string }{
		"a code in a text message": {"gated/sms.yaml", strings.Replace(approvedSMS, "{code}", "*384*1#", 1), "use {code}"},
		"a number on the menu":     {"gated/responder.yaml", strings.Replace(approvedResponder, "No active alert.", "Ring 0800-100-200.", 1), "use {code} or {number}"},
		"a number on a screen":     {"gated/screens.yaml", "internal_error: {en: \"Call 0800-XXX-XXX\", lg: \"Kuba {number}\"}\n", "use {code} or {number}"},
		"a short number":           {"gated/screens.yaml", "internal_error: {en: \"Call 123456\", lg: \"Kuba {number}\"}\n", "use {code} or {number}"},
		"a number in brackets":     {"gated/screens.yaml", "internal_error: {en: \"Call (0800) 100 200.\", lg: \"Kuba {number}\"}\n", "use {code} or {number}"},
		"a number with points":     {"gated/screens.yaml", "internal_error: {en: \"Call 0800.100.200\", lg: \"Kuba {number}\"}\n", "use {code} or {number}"},
		"a number in a reason":     {"gated/responder.yaml", strings.Replace(approvedResponder, "Too far", "Ring 0800 100 200", 1), "gated/responder.yaml: decline_reasons.transporter.too_far/en"},
		"a code in a question":     {"gated/tool1.yaml", strings.Replace(approvedTool1, "Q2 en", "Dial *384*1#", 1), "gated/tool1.yaml: danger.prompt/en"},
		"a number after the visit": {"gated/tool2.yaml", strings.Replace(approvedTool2, "outcome, lg", "Ring 0800 100 200, lg", 1), "gated/tool2.yaml: prompt/en"},
		"a number in an outcome":   {"gated/tool2.yaml", strings.Replace(approvedTool2, "{en: a,", "{en: Ring 0800 100 200,", 1), "gated/tool2.yaml: pending_tool2_outcome_1/en"},
		"no code":                  {"front-door.yaml", "free_number: 0800 100 200\n", "ussd_code"},
		"half a code":              {"front-door.yaml", "ussd_code: \"*384*\"\nfree_number: 0800 100 200\n", "ussd_code"},
		"no number":                {"front-door.yaml", "ussd_code: \"*284*77#\"\n", "free_number"},
	} {
		fs := minimalFS()
		if string(fs[change.file].Data) == change.data {
			t.Fatalf("%s: the case changes nothing", name)
		}
		fs[change.file] = &fstest.MapFile{Data: []byte(change.data)}
		if _, err := Load(fs); err == nil || !strings.Contains(err.Error(), change.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
