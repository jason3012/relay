package health

import (
	"testing"
	"time"
)

var (
	start  = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	policy = Policy{Limit: 5, Shorten: func(d time.Duration) time.Duration { return d }}
)

func fail(at time.Time) Report { return Report{Outcome: Failed, At: at} }

func paused(t *testing.T) State {
	t.Helper()
	s := State{}
	for i := range 10 {
		if s.Pauses != 0 {
			t.Fatalf("paused after only %d failures", i)
		}
		s = policy.After(s, fail(start))
	}
	if s.Pauses != 1 || !s.ResumeAt.Equal(start.Add(time.Minute)) {
		t.Fatalf("after 10 failures got %+v, want a 1 minute pause", s)
	}
	return s
}

func TestFailedTestsPauseLongerUpToAnHour(t *testing.T) {
	s, now := paused(t), start
	for _, minutes := range []int{2, 4, 8, 16, 32, 60, 60} {
		now = *s.ResumeAt
		s = policy.After(s, Report{Outcome: Failed, Test: true, At: now})
		if got := s.ResumeAt.Sub(now); got != time.Duration(minutes)*time.Minute {
			t.Errorf("paused for %v, want %d minutes", got, minutes)
		}
	}
}

func TestLeftoverFailuresDoNotLengthenThePause(t *testing.T) {
	s := paused(t)
	after := policy.After(s, fail(start.Add(time.Second)))
	if after.Pauses != 1 || !after.ResumeAt.Equal(*s.ResumeAt) {
		t.Errorf("got %+v, want the pause unchanged", after)
	}
}

func TestSuccessResumesGradually(t *testing.T) {
	s := paused(t)
	resumed := *s.ResumeAt
	for i, want := range []int{2, 3, 4, 0, 0} {
		s = policy.After(s, Report{Outcome: Succeeded, Test: i == 0, At: resumed})
		if s != (State{Allowance: want}) {
			t.Fatalf("got %+v, want only an allowance of %d", s, want)
		}
	}
}

func TestSuccessInterruptsARunOfFailures(t *testing.T) {
	s := State{}
	for range 5 {
		for range 9 {
			s = policy.After(s, fail(start))
		}
		s = policy.After(s, Report{Outcome: Succeeded, At: start})
	}
	if s != (State{}) {
		t.Errorf("got %+v, want a healthy endpoint", s)
	}
}

func TestRetryLaterHoldsWithoutCountingTowardAPause(t *testing.T) {
	s := State{}
	for i := range 50 {
		s = policy.After(s, Report{Outcome: RetryLater, Wait: time.Duration(50-i) * time.Minute, At: start})
	}
	if s.Pauses != 0 || s.FailuresInARow != 0 || !s.ResumeAt.Equal(start.Add(50*time.Minute)) {
		t.Errorf("got %+v, want no pause and the longest hold", s)
	}
}

func TestDisablingNeedsFiveDaysAndTenUnsuccessfulResponses(t *testing.T) {
	const days = 24 * time.Hour
	for _, outcome := range []Outcome{Failed, RetryLater} {
		s := State{}
		for i := range 9 {
			s = policy.After(s, Report{Outcome: outcome, At: start.Add(time.Duration(i) * 6 * days)})
		}
		if s.Disabled {
			t.Errorf("outcome %d: disabled after only 9 responses", outcome)
		}
		s.Unsuccessful = 100
		if policy.After(s, Report{Outcome: outcome, At: start.Add(5*days - time.Second)}).Disabled {
			t.Errorf("outcome %d: disabled before 5 days", outcome)
		}
		if !policy.After(s, Report{Outcome: outcome, At: start.Add(5 * days)}).Disabled {
			t.Errorf("outcome %d: not disabled after 5 days", outcome)
		}
	}
}

func TestALeftoverSuccessDoesNotCutAWaitShort(t *testing.T) {
	pause := paused(t)
	after := policy.After(pause, Report{Outcome: Succeeded, At: start.Add(time.Second)})
	if after.Pauses != 1 || !after.ResumeAt.Equal(*pause.ResumeAt) || after.Unsuccessful != 0 || after.FirstFailureAt != nil {
		t.Errorf("got %+v, want the same pause and a fresh five days", after)
	}
	hold := policy.After(State{}, Report{Outcome: RetryLater, Wait: time.Hour, At: start})
	after = policy.After(hold, Report{Outcome: Succeeded, At: start.Add(time.Second)})
	if after.ResumeAt == nil || !after.ResumeAt.Equal(start.Add(time.Hour)) || after.Allowance != 1 {
		t.Errorf("got %+v, want the hold kept", after)
	}
	after = policy.After(after, Report{Outcome: Succeeded, At: start.Add(time.Hour)})
	if after != (State{Allowance: 2}) {
		t.Errorf("got %+v, want it to resume gradually after the hold", after)
	}
}
