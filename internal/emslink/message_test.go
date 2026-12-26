package emslink

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

const ackJSON = `{"message_id":"019b5a00-0000-7000-8000-000000000006","schema_version":"1.0-draft.2","type":"incident.acknowledged",` +
	`"reference":"REF","occurred_at":"2026-12-01T06:01:30Z","acknowledgement":{"partner_incident_id":"TEST-0001"}}`

func ack(t *testing.T, edit ...string) []byte {
	t.Helper()
	s := strings.NewReplacer(append(edit, "REF", exampleRef)...).Replace(ackJSON)
	return []byte(s)
}

const exampleRef = "1234567894"

func TestDecodeRefusesWhatTheContractDoesNotName(t *testing.T) {
	if _, err := Decode(ack(t)); err != nil {
		t.Fatalf("the unchanged message must be valid: %v", err)
	}
	for name, edit := range map[string][]string{
		"a caller's number in an extra field": {`"occurred_at"`, `"phone":"+256772123456","occurred_at"`},
		"a note inside the body":              {`"partner_incident_id"`, `"note":"mother of two","partner_incident_id"`},
		"the same field twice":                {`"occurred_at"`, `"reference":"1234567894","occurred_at"`},
		"a sentence as an identifier":         {"TEST-0001", "call the husband"},
		"a local phone number":                {"TEST-0001", "0772123456"},
		"a phone number with its country":     {"TEST-0001", "256772123456"},
		"a phone number without the 0":        {"TEST-0001", "772123456"},
		"a phone number with hyphens":         {"TEST-0001", "0772-123-456"},
		"a phone number inside a code":        {"TEST-0001", "INC/0772123456"},
		"a phone number with dots":            {"TEST-0001", "0772.123.456"},
		"a phone number with slashes":         {"TEST-0001", "0772/123/456"},
		"a phone number with underscores":     {"TEST-0001", "256_772_123_456"},
		"the international prefix":            {"TEST-0001", "00256772123456"},
		"a split number after letters":        {"TEST-0001", "INC/0772-123-456"},
		"a split number after a year":         {"TEST-0001", "2026/0772-123-456"},
		"a number after a date":               {"TEST-0001", "2026-12-26/0772123456"},
		"a split number before a suffix":      {"TEST-0001", "772-123-456/B2"},
		"a wrong check digit":                 {"1234567894", "1234567890", "REF", "1234567890"},
		"a Kenyan number without its plus":    {"TEST-0001", "254712345678"},
		"a national identification number":    {"TEST-0001", "CM90012345678A"},
		"another version":                     {"1.0-draft.2", "2.0"},
		"an unknown type":                     {"incident.acknowledged", "incident.closed"},
		"the body of another type":            {"incident.acknowledged", "handover.confirmed"},
		"a second body beside the right one":  {`"acknowledgement"`, `"erasure":{"reason":"retention_end"},"acknowledgement"`},
		"a phone number as a field name":      {`"partner_incident_id"`, `"0772123456"`},
		"a second body that is null":          {`"acknowledgement"`, `"erasure":null,"acknowledgement"`},
		"a null identifier":                   {`"TEST-0001"`, "null"},
		"no time":                             {`"occurred_at":"2026-12-01T06:01:30Z",`, ""},
		"no message ID":                       {"019b5a00-0000-7000-8000-000000000006", "00000000-0000-0000-0000-000000000000"},
		"a second document":                   {"}}", "}}{}"},
	} {
		_, err := Decode(ack(t, edit...))
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
			continue
		}
		for _, value := range []string{"772", "husband", "mother"} {
			if strings.Contains(err.Error(), value) {
				t.Errorf("%s: the error repeats the value: %v", name, err)
			}
		}
	}
}

func TestPartnerIdentifiersThatAreNotPhoneNumbersPass(t *testing.T) {
	for _, id := range []string{"2026122600012", "KLA-2026-000145", "42", "a1b2c3", "2026-12-26/0147", "EMS.2026.77.12", "UG-912-0000772"} {
		if _, err := Decode(ack(t, "TEST-0001", id)); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// An incident number that works in December must work in January.
func TestDatedIncidentNumbersPassEveryDay(t *testing.T) {
	for _, format := range []string{"2006-0102-", "20060102-", "2006-01-02-", "2006/01/02/", "KLA-2006-0102-", "KLA-20060102-", "2006.0102."} {
		for d := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() < 2029; d = d.AddDate(0, 0, 1) {
			for _, n := range []string{"0001", "000123", "0000123"} {
				if err := checkCode("id", d.Format(format)+n); err != nil {
					t.Fatalf("%s: %v", d.Format(format)+n, err)
				}
			}
		}
	}
}

func TestOnlyTheAgreedFormOfAnIdentifierPasses(t *testing.T) {
	for id, ok := range map[string]bool{"KLA-2027-0101-000123": true, "TEST-AMB-1": true, "2026122600012": true, "UBB123A": true, "42": true,
		"Sarah-Nakato": false, "HIV-positive": false, "SARAH-NAKATO": false, "wife.of.John.2": false} {
		m, err := Decode(ack(t, "TEST-0001", id))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if err := EMS912().Check(m); (err == nil) != ok {
			t.Errorf("%s: err = %v, want accepted %v", id, err, ok)
		}
		if err := (Partner{}).Check(m); err == nil {
			t.Errorf("%s passed for a partner with no agreed form", id)
		}
	}
}

func TestADeclinedRequestNamesTheRequestAndNoUnit(t *testing.T) {
	base := func(body string) []byte {
		return []byte(strings.NewReplacer("REF", exampleRef, "incident.acknowledged", "ambulance.status",
			`"acknowledgement":{"partner_incident_id":"TEST-0001"}`, `"ambulance":`+body).Replace(ackJSON))
	}
	const req = `"request_id":"019b5a00-0000-7000-8000-0000000000aa"`
	for body, ok := range map[string]bool{
		`{"status":"declined",` + req + `}`:                                              true,
		`{"status":"declined"}`:                                                          false,
		`{"status":"accepted",` + req + `}`:                                              true,
		`{"status":"accepted"}`:                                                          false,
		`{"status":"at_facility","unit":"A-1","facility_id":"hc_1"}`:                     true,
		`{"status":"declined",` + req + `,"facility_id":"hc_1"}`:                         false,
		`{"status":"declined",` + req + `,"expected_arrival_at":"2026-12-01T07:00:00Z"}`: false,
		`{"status":"at_facility","unit":"A-1","facility_id":"0772-123-456"}`:             false,
		`{"status":"declined",` + req + `,"unit":"A-1"}`:                                 false,
		`{"status":"dispatched","unit":"A-1"}`:                                           true,
		`{"status":"dispatched"}`:                                                        false,
		`{"status":"on_the_way","unit":"A-1"}`:                                           false,
	} {
		if _, err := Decode(base(body)); (err == nil) != ok {
			t.Errorf("%s: err = %v, want valid %v", body, err, ok)
		}
	}
}

func FuzzDecodeMessage(f *testing.F) {
	f.Add([]byte(strings.Replace(ackJSON, "REF", exampleRef, 1)))
	f.Add([]byte(`{"type":"incident.created","incident":null}`))
	f.Add([]byte(strings.NewReplacer("REF", exampleRef, `{"partner_incident_id":"TEST-0001"}`, "{}").Replace(ackJSON)))
	f.Add([]byte(`{"incident":{"merged_into":""}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := Decode(data)
		if err != nil {
			return
		}
		first, err := Encode(m)
		if err != nil {
			t.Fatalf("a decoded message must encode: %v", err)
		}
		again, err := Decode(first)
		if err != nil {
			t.Fatalf("an encoded message must decode: %v", err)
		}
		if second, err := Encode(again); err != nil || !bytes.Equal(first, second) {
			t.Fatalf("not stable: %s and %s (%v)", first, second, err)
		}
	})
}

// 912 may acknowledge an incident without opening one of its own.
func TestAnEmptyAcknowledgementKeepsItsBody(t *testing.T) {
	m, err := Decode(ack(t, `{"partner_incident_id":"TEST-0001"}`, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := Encode(m)
	if err != nil || !strings.Contains(string(data), `"acknowledgement":{}`) {
		t.Fatalf("written as %s (%v)", data, err)
	}
}
