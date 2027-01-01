package worker

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryAfter(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		status int
		header string
		want   time.Duration
	}{
		{429, "120", 2 * time.Minute},
		{503, "120", 2 * time.Minute},
		{503, now.Add(time.Hour).Format(http.TimeFormat), time.Hour},
		{429, "999999999999", 10 * time.Hour},
		{429, now.AddDate(1, 0, 0).Format(http.TimeFormat), 10 * time.Hour},
		{500, "120", 0},
		{200, "120", 0},
		{429, "", 0},
		{429, "0", 0},
		{429, "-5", 0},
		{429, "soon", 0},
		{429, now.Add(-time.Hour).Format(http.TimeFormat), 0},
	} {
		res := &http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.header}}}
		got, ok := retryAfter(res, now)
		if ok != (tc.want > 0) || ok && got != tc.want {
			t.Errorf("%d %q: got %v %v, want %v", tc.status, tc.header, got, ok, tc.want)
		}
	}
}
