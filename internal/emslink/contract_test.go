package emslink

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

type schema struct {
	Required   []string       `yaml:"required"`
	Properties map[string]any `yaml:"properties"`
	Enum       []string       `yaml:"enum"`
}

type contract struct {
	Info       struct{ Version, Description string }
	Components struct {
		Schemas  map[string]schema
		Examples map[string]struct{ Value map[string]any }
	}
}

func readContract(t *testing.T) contract {
	t.Helper()
	raw, err := os.ReadFile("../../api/ems/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var c contract
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }

func strs[T ~string](in []T) []string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = string(v)
	}
	return out
}

// A partner builds from the contract file, so it must say what the code does.
func TestContractMatchesTheCode(t *testing.T) {
	c := readContract(t)
	if c.Info.Version != SchemaVersion {
		t.Errorf("contract version %q, code %q", c.Info.Version, SchemaVersion)
	}
	for name, v := range map[string]any{
		"Incident": Incident{}, "Location": Location{}, "Place": Place{}, "Landmark": Landmark{}, "Zone": Zone{}, "Times": Times{},
		"AmbulanceRequest": AmbulanceRequest{}, "Withdrawal": Withdrawal{}, "Erasure": Erasure{}, "Handover": Handover{}, "NoHandover": NoHandover{},
		"Acknowledgement": Acknowledgement{}, "Ambulance": Ambulance{}, "Confirmation": Confirmation{}, "Page": Page{},
	} {
		var fields, required []string
		for f := range reflect.TypeOf(v).Fields() {
			tag, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields = append(fields, tag)
			// The code can write every incident without T1, but refuses to.
			if opts == "" || (name == "Times" && (tag == "t1" || tag == "t2")) {
				required = append(required, tag)
			}
		}
		var listed []string
		for p := range c.Components.Schemas[name].Properties {
			listed = append(listed, p)
		}
		if !slices.Equal(sorted(fields), sorted(listed)) {
			t.Errorf("%s: code has %v, contract has %v", name, sorted(fields), sorted(listed))
		}
		if !slices.Equal(sorted(required), sorted(c.Components.Schemas[name].Required)) {
			t.Errorf("%s: code requires %v, contract requires %v", name, sorted(required), sorted(c.Components.Schemas[name].Required))
		}
	}
	enum := func(schemaName, property string) []string {
		s := c.Components.Schemas[schemaName]
		if property == "" {
			return s.Enum
		}
		prop := s.Properties[property].(map[string]any)
		if items, ok := prop["items"].(map[string]any); ok {
			prop = items
		}
		var out []string
		for _, v := range prop["enum"].([]any) {
			out = append(out, fmt.Sprint(v))
		}
		return out
	}
	for where, pair := range map[string][2][]string{
		"severity": {strs(Severities), enum("Severity", "")}, "category": {Categories, enum("Category", "")}, "age band": {AgeBands, enum("AgeBand", "")},
		"status": {strs(Statuses), enum("Incident", "status")}, "roles": {Roles, enum("Incident", "responders_arrived")},
		"quality": {Qualities, enum("Location", "quality")}, "ambulance": {AmbulanceStatuses, enum("Ambulance", "status")},
		"erasure": {ErasureReasons, enum("Erasure", "reason")}, "receiving unit": {ReceivingUnits, enum("Confirmation", "receiving_unit")}, "reasons": {PendingReasons, enum("AmbulanceRequest", "reason_code")},
	} {
		if !slices.Equal(sorted(pair[0]), sorted(pair[1])) {
			t.Errorf("%s: code has %v, contract has %v", where, pair[0], pair[1])
		}
	}
}

func TestContractExamplesAreValidMessages(t *testing.T) {
	seen := map[Type]bool{}
	for name, ex := range readContract(t).Components.Examples {
		raw, err := json.Marshal(ex.Value)
		if err != nil {
			t.Fatal(err)
		}
		m, err := Decode(raw)
		if err != nil {
			t.Errorf("example %s: %v", name, err)
		}
		seen[m.Type] = true
	}
	for typ := range BodyOf {
		if !seen[typ] && typ != IncidentUpdated {
			t.Errorf("the contract has no example of %s", typ)
		}
	}
}

// The DPO and the partner must see how sensitive each field is, also a new one.
func TestEveryFieldHasADataClass(t *testing.T) {
	classes := []string{"health", "place", "pseudonym", "operational", "link"}
	schemas := readContract(t).Components.Schemas
	raw, err := os.ReadFile("../../api/ems/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]map[string]any
		}
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for name, s := range schemas {
		// An answer about places or an error is not about an incident.
		if name == "ReferenceData" || name == "ReferencePlace" || name == "Problem" || strings.HasSuffix(name, "Message") {
			continue
		}
		for field, v := range s.Properties {
			prop := v.(map[string]any)
			class, own := prop["x-data-class"].(string)
			if ref, ok := prop["$ref"].(string); ok && !own {
				target := doc.Components.Schemas[ref[strings.LastIndex(ref, "/")+1:]]
				if target["type"] == "object" {
					continue // its fields have classes of their own
				}
				class, _ = target["x-data-class"].(string)
			}
			if items, ok := prop["items"].(map[string]any); ok && items["$ref"] != nil {
				continue
			}
			if checked++; !slices.Contains(classes, class) {
				t.Errorf("%s.%s has the data class %q", name, field, class)
			}
		}
	}
	if checked < 40 {
		t.Errorf("only %d fields checked", checked)
	}
}

func TestTheContractStatesTheTimeLimits(t *testing.T) {
	text := strings.Join(strings.Fields(readContract(t).Info.Description), " ")
	for _, want := range []string{fmt.Sprintf("more than %d minutes ahead", int(maxAhead.Minutes())), fmt.Sprintf("more than %d days old", int(maxAge.Hours()/24)),
		fmt.Sprintf("`expected_arrival_at` that is more than %d hours ahead", int(maxTravel.Hours()))} {
		if !strings.Contains(text, want) {
			t.Errorf("the contract does not say %q", want)
		}
	}
}
