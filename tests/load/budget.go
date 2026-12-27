// Package load holds the load targets that the load test meets
// (tests/e2e/load_test.go).
package load

import "time"

// The M7 load targets (roadmap phase 8), and the time a USSD answer may take
// (SautiUSSDLatencyHigh). A mobile network drops a session whose answer takes
// more than a few seconds.
const (
	Sessions  = 200 // callers in the middle of a report at the same moment
	Incidents = 50  // emergencies open at the same moment
	AnswerP95 = 800 * time.Millisecond
)
