// Package health decides when an endpoint is slowed down, paused, tested and
// disabled. It is plain calculation, with no database or clock of its own.
package health

import "time"

const (
	failuresBeforePause = 10
	firstPause          = time.Minute
	longestPause        = time.Hour

	// Both must be reached. The count protects a quiet endpoint that failed
	// only once or twice in five days.
	disableAfter        = 5 * 24 * time.Hour
	disableUnsuccessful = 10
)

type Outcome int

const (
	Succeeded Outcome = iota
	Failed
	// RetryLater is a 429 or 503 that says how long to wait.
	RetryLater
)

// State is an endpoint's recent history. The zero State is a healthy endpoint.
type State struct {
	// FailuresInARow does not count RetryLater.
	FailuresInARow int
	// Unsuccessful counts everything since the last success.
	Unsuccessful   int
	FirstFailureAt *time.Time
	// Pauses counts pauses since the last success. Above zero, the endpoint
	// gets one test delivery at a time.
	Pauses int
	// ResumeAt is when sending may start again after a pause or RetryLater.
	ResumeAt *time.Time
	// Allowance limits requests at once while the endpoint resumes. Zero means
	// only the normal limit applies.
	Allowance int
	Disabled  bool
}

// Report is what one attempt showed.
type Report struct {
	Outcome Outcome
	// Wait is how long to hold off after RetryLater.
	Wait time.Duration
	Test bool
	At   time.Time
}

type Policy struct {
	// Limit is the most requests at once for one endpoint.
	Limit int
	// Shorten speeds up long waits for tests and demos.
	Shorten func(time.Duration) time.Duration
}

// After returns the endpoint's state once an attempt is reported.
func (p Policy) After(s State, r Report) State {
	if s.Disabled {
		return s
	}
	if r.Outcome == Succeeded {
		next := State{}
		if s.Pauses > 0 {
			next.Allowance = 2
		} else if s.Allowance > 0 {
			next.Allowance = s.Allowance + 1
		}
		if next.Allowance >= p.Limit {
			next.Allowance = 0
		}
		return next
	}

	s.Unsuccessful++
	if s.FirstFailureAt == nil {
		s.FirstFailureAt = &r.At
	}
	if s.Unsuccessful >= disableUnsuccessful && r.At.Sub(*s.FirstFailureAt) >= p.Shorten(disableAfter) {
		s.Disabled = true
		return s
	}

	if r.Outcome == RetryLater {
		s.resumeNoEarlierThan(r.At.Add(r.Wait))
		s.Allowance = 1
		return s
	}
	s.FailuresInARow++
	// Requests already in progress when a pause began also end here. Only the
	// test says whether to pause again.
	if r.Test || (s.Pauses == 0 && s.FailuresInARow >= failuresBeforePause) {
		s.Pauses++
		s.resumeNoEarlierThan(r.At.Add(p.Shorten(pauseLength(s.Pauses))))
	}
	return s
}

func (s *State) resumeNoEarlierThan(t time.Time) {
	if s.ResumeAt == nil || t.After(*s.ResumeAt) {
		s.ResumeAt = &t
	}
}

func pauseLength(pauses int) time.Duration {
	length := firstPause
	for range pauses - 1 {
		if length *= 2; length >= longestPause {
			return longestPause
		}
	}
	return length
}
