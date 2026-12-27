package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// FrontDoor is front-door.yaml: what people dial (ADR-0067). A text names the
// code as {code} and the number as {number}. Typed into the text, they would
// send people to a dead code after the network assigns another one (F-34).
type FrontDoor struct {
	USSDCode   string `yaml:"ussd_code"`
	FreeNumber string `yaml:"free_number"`
}

var (
	wholeCode   = regexp.MustCompile(`^\*[0-9]{2,4}(\*[0-9]{1,8})*#$`)
	wholeNumber = regexp.MustCompile(`^[0-9][0-9X -]{4,14}[0-9X]$`)
	typedCode   = regexp.MustCompile(`\*[0-9][0-9*]*#`)
	typedNumber = regexp.MustCompile(`[0-9][0-9X -]{6,}[0-9X]`)
)

// write puts the code and the number into every text that names them, and
// refuses a text in which somebody typed one.
func (d FrontDoor) write(b *Bundle) error {
	if !wholeCode.MatchString(d.USSDCode) {
		return fmt.Errorf("config: front-door.yaml: ussd_code %q must look like *384*1#", d.USSDCode)
	}
	if !wholeNumber.MatchString(d.FreeNumber) {
		return fmt.Errorf("config: front-door.yaml: free_number %q must be a phone number", d.FreeNumber)
	}
	var problems []string
	typed := func(where, lang, text string) {
		if typedCode.MatchString(text) || typedNumber.MatchString(text) {
			problems = append(problems, fmt.Sprintf("%s/%s: a code or a number is written into the text: use {code} or {number}", where, lang))
		}
	}
	fill := func(where string, t map[string]string) {
		for lang, text := range t {
			typed(where, lang, text)
			t[lang] = strings.NewReplacer("{code}", d.USSDCode, "{number}", d.FreeNumber).Replace(text)
		}
	}
	fill("gated/screens.yaml: internal_error", b.Screens.InternalError)
	for name, t := range b.SMS.Templates {
		fill("gated/sms.yaml: "+name, t)
	}
	for name, t := range b.Responder.Menu {
		fill("gated/responder.yaml: menu."+name, t)
	}
	// The questions name neither, so there is nothing to fill in.
	for _, x := range b.Tool1.Texts() {
		typed("gated/tool1.yaml: "+x[0], x[1], x[2])
	}
	for lang, text := range b.Tool2.Prompt {
		typed("gated/tool2.yaml: prompt", lang, text)
	}
	for _, o := range slices.Concat(b.Tool2.Outcomes, b.Tool2.Actions) {
		for lang, text := range o.Label {
			typed("gated/tool2.yaml: "+o.Code, lang, text)
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New("config: " + strings.Join(problems, "; "))
	}
	return nil
}
