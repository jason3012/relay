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

func quick(outcome Outcome) Report { return Report{Outcome: outcome, Took: SlowAfter - 1, At: start} }

func slow(outcome Outcome) Report { return Report{Outcome: outcome, Took: SlowAfter, At: start} }

func TestOneSlowAnswerMakesAnEndpointSlowUntilTenQuickOnes(t *testing.T) {
	for _, outcome := range []Outcome{Succeeded, Failed, RetryLater} {
		if s := policy.After(State{}, quick(outcome)); s.QuickNeeded != 0 {
			t.Errorf("outcome %d: an answer just under a second made it slow", outcome)
		}
		s := policy.After(State{}, slow(outcome))
		for i := range 9 {
			if s.QuickNeeded == 0 {
				t.Fatalf("outcome %d: quick again after %d quick answers", outcome, i)
			}
			s = policy.After(s, quick(outcome))
		}
		// A slow answer now starts the count again.
		s = policy.After(s, slow(outcome))
		for range 9 {
			s = policy.After(s, quick(outcome))
		}
		if s.QuickNeeded == 0 {
			t.Errorf("outcome %d: a slow answer did not restart the count", outcome)
		}
		if s = policy.After(s, quick(outcome)); s.QuickNeeded != 0 {
			t.Errorf("outcome %d: still slow after 10 quick answers in a row", outcome)
		}
	}
}

func TestStaysSlowWhileAnotherRequestRunsLong(t *testing.T) {
	r := quick(Succeeded)
	r.OthersSlow = true
	s := State{QuickNeeded: 10}
	for range 20 {
		s = policy.After(s, r)
	}
	if s.QuickNeeded == 0 {
		t.Fatal("recovered while another request had run for over a second")
	}
	if s = policy.After(s, quick(Succeeded)); s.QuickNeeded != 0 {
		t.Errorf("got %+v, want it to recover once the long request is gone", s)
	}
}

func TestRecoveringFromSlowResumesGradually(t *testing.T) {
	for _, c := range []struct{ limit, before, want int }{
		{5, 0, 2}, // no allowance means the full limit
		{5, 3, 2},
		{5, 1, 2}, // a success raises 1 to 2, as always
		{2, 0, 0}, // the endpoint's own limit is no higher
		{1, 0, 0},
	} {
		p := Policy{Limit: c.limit, Shorten: policy.Shorten}
		got := p.After(State{QuickNeeded: 1, Allowance: c.before}, quick(Succeeded))
		if got != (State{Allowance: c.want}) {
			t.Errorf("limit %d, allowance %d: got %+v, want an allowance of %d", c.limit, c.before, got, c.want)
		}
	}
	if got := policy.After(State{QuickNeeded: 1, Allowance: 1}, quick(Failed)); got.Allowance != 1 {
		t.Errorf("recovering raised the allowance from 1 to %d", got.Allowance)
	}
}

func TestSlownessSurvivesPausesAndHolds(t *testing.T) {
	later, past := start.Add(time.Hour), start.Add(-time.Hour)
	for name, s := range map[string]State{
		"running":         {},
		"paused":          {Pauses: 1, ResumeAt: &later},
		"on hold":         {Allowance: 1, ResumeAt: &later},
		"ready to resume": {Pauses: 1, ResumeAt: &past},
		"resuming":        {Allowance: 3},
	} {
		s.QuickNeeded = 10
		r := quick(Succeeded)
		r.Test = name == "ready to resume"
		if got := policy.After(s, r).QuickNeeded; got != 9 {
			t.Errorf("%s: owes %d quick answers after one of 10, want 9", name, got)
		}
	}
}
