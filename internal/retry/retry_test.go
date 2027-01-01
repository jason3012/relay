package retry

import (
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	want := []time.Duration{5 * time.Second, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 5 * time.Hour, 10 * time.Hour, 10 * time.Hour}
	for _, speed := range []Clock{1, 60} {
		for i, base := range want {
			base = time.Duration(float64(base) / float64(speed))
			seen := map[time.Duration]bool{}
			for range 200 {
				got, ok := speed.Wait(i + 1)
				if !ok || got < base*89/100 || got > base*111/100 {
					t.Fatalf("speed %v, after attempt %d: got %v %v, want about %v", speed, i+1, got, ok, base)
				}
				seen[got] = true
			}
			if len(seen) < 100 {
				t.Errorf("after attempt %d: waits barely vary", i+1)
			}
		}
		if _, ok := speed.Wait(8); ok {
			t.Error("a ninth attempt was allowed")
		}
	}
}
