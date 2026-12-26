package emshttp

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// A partner must find each limit and each error in the contract, and not learn
// of it from a refusal.
func TestTheContractStatesTheLimitsAndEveryError(t *testing.T) {
	raw, err := os.ReadFile("../../../api/ems/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type operation struct {
		Description string
		Parameters  []struct {
			Name   string
			Schema struct{ Default, Maximum int }
		}
		Responses map[string]any
	}
	var c struct {
		Info       struct{ Description string }
		Paths      map[string]map[string]operation
		Webhooks   map[string]map[string]operation
		Components struct {
			Schemas struct {
				Problem struct {
					Properties struct{ Code struct{ Enum []string } }
				} `yaml:"Problem"`
			}
		}
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for _, want := range []string{fmt.Sprintf("%d requests a second", ratePerSecond), fmt.Sprintf("%d at once in a burst", burst),
		fmt.Sprintf("%d at the same time", maxInFlight), fmt.Sprintf("at most %d KiB", maxBody>>10)} {
		if !strings.Contains(flat(c.Info.Description), want) {
			t.Errorf("the contract does not say %q", want)
		}
	}
	messages := c.Paths["/messages"]
	limits := 0
	for _, p := range messages["get"].Parameters {
		if p.Name != "limit" {
			continue
		}
		limits++
		if p.Schema.Default != defaultLimit || p.Schema.Maximum != maxLimit {
			t.Errorf("limit: contract has %+v, code has %d and %d", p.Schema, defaultLimit, maxLimit)
		}
	}

	if limits != 1 {
		t.Errorf("the contract has %d parameters named limit, want 1", limits)
	}

	number := map[string]string{} // the name of a status in net/http, without its spaces
	for code := 400; code < 600; code++ {
		number["http.Status"+strings.ReplaceAll(http.StatusText(code), " ", "")] = strconv.Itoa(code)
	}
	codes, statuses := map[string]bool{}, map[string]bool{}
	source := ""
	for _, f := range []string{"server.go", "guard.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		source += string(b)
	}
	for _, m := range regexp.MustCompile(`problem\(w, (http\.Status\w+), "(\w+)"`).FindAllStringSubmatch(source, -1) {
		codes[m[2]] = true
		statuses[number[m[1]]] = true
	}
	if got, want := slices.Sorted(maps.Keys(codes)), slices.Sorted(slices.Values(c.Components.Schemas.Problem.Properties.Code.Enum)); !slices.Equal(got, want) {
		t.Errorf("error codes: code has %v, contract has %v", got, want)
	}
	var listed []string
	for status := range messages["post"].Responses {
		if n, _ := strconv.Atoi(status); n >= 400 {
			listed = append(listed, status)
		}
	}
	slices.Sort(listed)
	if got := slices.Sorted(maps.Keys(statuses)); !slices.Equal(got, listed) {
		t.Errorf("error statuses: the server gives %v, POST in the contract has %v", got, listed)
	}

	said, _, _ := strings.Cut(flat(c.Webhooks["sautiMessage"]["post"].Description), "you refuse this one message")
	for code := 400; code < 500; code++ {
		if listed := strings.Contains(said, strconv.Itoa(code)); listed != refusesOne(code) {
			t.Errorf("status %d: the contract says that it refuses one message: %v, the client: %v", code, listed, refusesOne(code))
		}
	}
}
