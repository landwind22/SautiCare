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
	typedNumber = regexp.MustCompile(`[0-9][0-9X ()./-]{4,}[0-9X]`) // as short as wholeNumber
	// shortNumbers is a choice of Uganda's emergency numbers, such as 999 / 112.
	// Only these: +256/800/100/200 is a phone number.
	shortNumbers = regexp.MustCompile(`^(999|112|912)([ /]{1,3}(999|112|912))+$`)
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
	tokens := strings.NewReplacer("{code}", d.USSDCode, "{number}", d.FreeNumber)
	filled := func(where, lang, text string) string {
		number := slices.ContainsFunc(typedNumber.FindAllString(text, -1), func(n string) bool { return !shortNumbers.MatchString(n) })
		if typedCode.MatchString(text) || number {
			problems = append(problems, fmt.Sprintf("%s/%s: a code or a number is written into the text: use {code} or {number}", where, lang))
		}
		return tokens.Replace(text)
	}
	fill := func(where string, t map[string]string) {
		for lang, text := range t {
			t[lang] = filled(where, lang, text)
		}
	}
	fill("gated/screens.yaml: internal_error", b.Screens.InternalError)
	for name, t := range b.SMS.Templates {
		fill("gated/sms.yaml: "+name, t)
	}
	for name, t := range b.Responder.Menu {
		fill("gated/responder.yaml: menu."+name, t)
	}
	for role, reasons := range b.Responder.DeclineReasons {
		for _, r := range reasons {
			fill("gated/responder.yaml: decline_reasons."+role+"."+r.Code, r.Label)
		}
	}
	b.Tool1.each(func(name, lang, text string) string { return filled("gated/tool1.yaml: "+name, lang, text) })
	fill("gated/tool2.yaml: prompt", b.Tool2.Prompt)
	for _, o := range slices.Concat(b.Tool2.Outcomes, b.Tool2.Actions) {
		fill("gated/tool2.yaml: "+o.Code, o.Label)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New("config: " + strings.Join(problems, "; "))
	}
	return nil
}
