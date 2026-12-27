package main

import (
	"errors"
	"testing"

	"sautihealth.com/sauti/internal/audit"
)

// An entry that a slow write commits while the stores are compared is not a gap.
func TestASlowWriteIsNoGap(t *testing.T) {
	late, other := audit.Gap{Problem: audit.GapNotInLog}, audit.Gap{Problem: audit.GapChanged}
	for name, tc := range map[string]struct {
		looks [][]audit.Gap
		gaps  int
	}{
		"nothing is wrong":              {[][]audit.Gap{nil}, 0},
		"it came meanwhile":             {[][]audit.Gap{{late}, nil}, 0},
		"it is still not there":         {[][]audit.Gap{{late}, {late}}, 1},
		"a gap that no write can cause": {[][]audit.Gap{{late, other}}, 2},
	} {
		n := 0
		gaps, err := settled(func() ([]audit.Gap, error) { n++; return tc.looks[min(n, len(tc.looks))-1], nil })
		if err != nil || len(gaps) != tc.gaps || n != len(tc.looks) {
			t.Errorf("%s: %d gaps after %d looks, %v; want %d after %d", name, len(gaps), n, err, tc.gaps, len(tc.looks))
		}
	}
	if _, err := settled(func() ([]audit.Gap, error) { return []audit.Gap{late}, errors.New("no store") }); err == nil {
		t.Error("a store that cannot be read is not reported")
	}
}
