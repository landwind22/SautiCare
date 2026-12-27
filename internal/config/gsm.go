package config

import "strings"

// gsm7Basic is the GSM 03.38 default alphabet (basic table only). Characters
// from the extension table ({ } [ ] ~ \ | ^ €) take two septets and are not
// rendered alike by every network, so caller-facing USSD text uses the basic
// table only and the length gate counts one character per septet.
const gsm7Basic = "@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞÆæßÉ !\"#¤%&'()*+,-./0123456789:;<=>?" +
	"¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà"

var gsm7Set = func() map[rune]bool {
	m := map[rune]bool{}
	for _, r := range gsm7Basic {
		m[r] = true
	}
	return m
}()

// gsm7Spelling writes what a phone keyboard offers for Luganda, and the basic
// table lacks, as people spell it without it.
var gsm7Spelling = strings.NewReplacer("ŋ", "ng'", "Ŋ", "Ng'", "’", "'", "‘", "'")

// ToGSM7 spells Luganda's ŋ and curly apostrophes with letters of the basic
// table. Any other character stays as it is.
func ToGSM7(s string) string { return gsm7Spelling.Replace(s) }

// IsGSM7 reports whether every character of s is in the GSM 03.38 basic
// table.
func IsGSM7(s string) bool {
	for _, r := range s {
		if !gsm7Set[r] {
			return false
		}
	}
	return true
}
