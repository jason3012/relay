// Package health decides when an endpoint counts as slow, is held back, paused,
// tested and disabled. It is plain calculation, with no database or clock of its
// own.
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

// An endpoint is slow once a request has taken SlowAfter, until it has given
// QuickToRecover quicker answers in a row.
const (
	SlowAfter      = time.Second
	QuickToRecover = 10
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
	// Pauses counts pauses since the endpoint last resumed. Above zero, the endpoint
	// gets one test delivery at a time.
	Pauses int
	// ResumeAt is when sending may start again after a pause or RetryLater.
	ResumeAt *time.Time
	// Allowance limits requests at once while the endpoint resumes. Zero means
	// only the normal limit applies.
	Allowance int
	// QuickNeeded is how many quick answers a slow endpoint still owes before
	// it counts as quick again. Zero is a quick endpoint.
	QuickNeeded int
	Disabled    bool
}

// Report is what one attempt showed.
type Report struct {
	Outcome Outcome
	// Wait is how long to hold off after RetryLater.
	Wait time.Duration
	Test bool
	// Took is how long the request ran.
	Took time.Duration
	// OthersSlow means another request to the endpoint has already run for
	// SlowAfter.
	OthersSlow bool
	At         time.Time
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
	next := p.afterOutcome(s, r)
	next.QuickNeeded = s.QuickNeeded
	return p.afterTime(next, r)
}

// afterTime looks only at how long the answer took. An endpoint that fails
// quickly is not slow, and pausing handles it.
func (p Policy) afterTime(s State, r Report) State {
	if r.Took >= SlowAfter {
		s.QuickNeeded = QuickToRecover
		return s
	}
	if s.QuickNeeded == 0 || s.QuickNeeded == 1 && r.OthersSlow {
		return s
	}
	s.QuickNeeded--
	// Many endpoints may recover together, so each resumes gradually.
	if s.QuickNeeded == 0 && p.Limit > 2 && (s.Allowance == 0 || s.Allowance > 2) {
		s.Allowance = 2
	}
	return s
}

func (p Policy) afterOutcome(s State, r Report) State {
	if r.Outcome == Succeeded {
		return p.afterSuccess(s, r)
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

func (p Policy) afterSuccess(s State, r Report) State {
	next := State{Allowance: s.Allowance}
	// A request that was already in progress can succeed after a pause or hold
	// began. It proves the endpoint is alive, but does not cut the wait short.
	if s.ResumeAt != nil && s.ResumeAt.After(r.At) {
		next.ResumeAt = s.ResumeAt
	}
	if s.Pauses > 0 && !r.Test {
		next.Pauses, next.ResumeAt = s.Pauses, s.ResumeAt
		return next
	}
	if next.ResumeAt != nil {
		return next
	}
	if s.Pauses > 0 {
		next.Allowance = 2
	} else if s.Allowance > 0 {
		next.Allowance++
	}
	if next.Allowance >= p.Limit {
		next.Allowance = 0
	}
	return next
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
