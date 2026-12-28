package ivr

import (
	"slices"
	"strconv"

	"sautihealth.com/sauti/internal/config"
	"sautihealth.com/sauti/internal/dispatch"
	"sautihealth.com/sauti/internal/intake"
	"sautihealth.com/sauti/internal/location"
)

// Sound IDs are derived from the prompt, so the recording team's catalogue
// (telephony/prompts/catalogue.yaml) follows the Tool 1 catalogue and the
// gazetteer without extra configuration. Every ID resolves to a file under
// Asterisk's sounds directory, recorded by human speakers in each language
// (Guide §4); nothing is synthesised and nothing is recorded from callers.
func base(lang string) string { return "sauti/" + lang + "/" }

// Sounds returns the sound IDs that voice a prompt, in order.
func Sounds(pr intake.Prompt) []string {
	b := base(pr.Lang)
	var out []string
	if pr.Notice != "" {
		if pr.Lang == "*" { // before a language is chosen: the bilingual notice
			out = append(out, "sauti/invalid")
		} else {
			out = append(out, b+"invalid")
		}
	}
	switch pr.Kind {
	case intake.KindLanguage:
		out = append(out, "sauti/language")
		for _, o := range pr.Options {
			out = append(out, base(o.Value)+"press-"+strconv.Itoa(o.Digit), base(o.Value)+"language-"+o.Value)
		}
		return out
	case intake.KindSpecificDanger:
		out = append(out, b+"specific_danger-"+pr.Key)
	case intake.KindCallback:
		if len(pr.Options) == 0 {
			out = append(out, b+"callback-withheld")
		} else {
			out = append(out, b+"callback")
		}
	case intake.KindSuspended:
		return append(append(out, b+"suspended"), spokenNumber(pr.Reference)...)
	case intake.KindComplete:
		out = append(append(out, b+"complete"), spokenNumber(pr.Reference)...)
		return append(out, b+"first_aid-"+pr.Key)
	default:
		out = append(out, b+string(pr.Kind))
	}
	for _, o := range pr.Options {
		out = append(out, b+"press-"+strconv.Itoa(o.Digit), b+string(pr.Kind)+"-"+o.Value)
	}
	return out
}

// Recordings lists every recording that Sauti can play, sorted: for the screens of
// Tool 1 with the wards in force (prompts) and for the other calls of b. The
// catalogue lists the same.
func Recordings(prompts []intake.Prompt, b config.Bundle) []string {
	all := slices.Concat(Fallback(), AlertSounds(b.Tool1, b.Responder), OutboundSounds(b.Responder), BridgeSounds(b.Responder.Languages))
	for _, pr := range prompts {
		all = append(all, Sounds(pr)...)
	}
	for _, s := range offerSound {
		all = append(all, s)
	}
	for d := range 10 {
		all = append(all, "sauti/digits/"+strconv.Itoa(d))
	}
	all = slices.DeleteFunc(all, func(s string) bool { return s == GroupPause }) // Asterisk's own
	slices.Sort(all)
	return slices.Compact(all)
}

// GroupPause is one second of silence between the groups of a spoken number
// (F-39). It is one of Asterisk's own core sounds, not a recording of Sauti's,
// so the prompt catalogue does not list it.
const GroupPause = "silence/1"

// spokenNumber says a number digit by digit. A space in it is a pause.
func spokenNumber(grouped string) []string {
	var out []string
	for _, r := range grouped {
		switch {
		case r >= '0' && r <= '9':
			out = append(out, "sauti/digits/"+string(r))
		case r == ' ':
			out = append(out, GroupPause)
		}
	}
	return out
}

// spokenCondition says the colour and the category, as far as they are known.
func spokenCondition(lang string, f dispatch.MessageFacts) []string {
	var out []string
	if f.Severity != "" {
		out = append(out, base(lang)+"alert-colour-"+string(f.Severity))
	}
	if f.Category != "" {
		out = append(out, base(lang)+"alert-category-"+f.Category)
	}
	return out
}

// spokenPlace says the ward and the landmark when the gazetteer in force has
// them. A landmark that the caller typed is never spoken.
func spokenPlace(lang string, g location.File, f dispatch.MessageFacts) []string {
	var out []string
	if w, ok := g.Ward(f.Ward); ok {
		out = append(out, base(lang)+"ward-"+w.ID)
	}
	if l, ok := g.Landmark(f.Landmark); ok {
		out = append(out, base(lang)+"landmark-"+l.ID)
	}
	return out
}

// Fallback lists the bilingual messages the dialplan's fallback context
// plays (telephony/asterisk/extensions.conf): before it rings a coordinator
// (when ivr-controller is down, or hands over a call it cannot serve),
// between tries, and the closing message after the last. The language may
// not be known yet, so each is one recording in both languages.
func Fallback() []string {
	return []string{"sauti/fallback", "sauti/fallback-hold", fallbackClosing}
}

const fallbackClosing = "sauti/fallback-closing"
