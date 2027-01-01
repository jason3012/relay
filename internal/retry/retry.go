// Package retry decides when a delivery is attempted again.
package retry

import (
	"math/rand/v2"
	"time"
)

// waits[n] follows attempt n+1, so there are 8 attempts in total.
var waits = []time.Duration{
	5 * time.Second,
	5 * time.Minute,
	30 * time.Minute,
	2 * time.Hour,
	5 * time.Hour,
	10 * time.Hour,
	10 * time.Hour,
}

// Clock runs Relay's long waits faster for tests and demos. 1 is real time,
// and 60 makes a minute pass in a second.
type Clock float64

func (c Clock) Shorten(d time.Duration) time.Duration {
	return time.Duration(float64(d) / float64(c))
}

// Wait returns the wait after a delivery has used this many attempts, varied by
// up to 10% either way so that deliveries that failed together spread out.
// ok is false when no attempts are left.
func (c Clock) Wait(attemptsUsed int) (wait time.Duration, ok bool) {
	if attemptsUsed > len(waits) {
		return 0, false
	}
	variation := 0.9 + 0.2*rand.Float64()
	return c.Shorten(time.Duration(float64(waits[attemptsUsed-1]) * variation)), true
}
