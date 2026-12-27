package ari

import (
	"cmp"
	"regexp"
	"strconv"
)

// Asterisk's supported release line, and the first release of it without the
// flaws published on 8 December 2026 (GHSA-vrfp-mg3q-3959, GHSA-wcvv-g26m-wx5c,
// GHSA-8jw3-ccr9-xrmf, GHSA-589g-qgf8-m6mx).
const (
	SupportedMajor = 22
	MinimumVersion = "22.10.1"
)

var release = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// Supported reports whether an Asterisk version is one that Sauti is meant to
// run on: a plain release of SupportedMajor, MinimumVersion or later. A
// certified, pre-release or self-built version is not one Sauti can judge.
func Supported(version string) bool {
	got, minimum := release.FindStringSubmatch(version), release.FindStringSubmatch(MinimumVersion)
	if got == nil || got[1] != strconv.Itoa(SupportedMajor) {
		return false
	}
	for i := 1; i < len(got); i++ {
		a, _ := strconv.Atoi(got[i])
		b, _ := strconv.Atoi(minimum[i])
		if c := cmp.Compare(a, b); c != 0 {
			return c > 0
		}
	}
	return true
}
