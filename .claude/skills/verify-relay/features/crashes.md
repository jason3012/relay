# Retries, pausing and crashes

Relay keeps its promise while parts of it, and its customers' endpoints, fail.

## Sub-features
- A failed delivery is retried, up to 8 attempts.
- An endpoint that keeps failing is paused, tested, and disabled after 5 days.
- Killing any process loses no accepted event.

## How to get to it (user POV)
Nothing to call. The dashboard shows paused endpoints, retries and failures.

## Driving it with relaydemo
`go run ./cmd/relaydemo run demo`. Proof: `Lost` is 0, `Submissions repeated during crashes` is above 0, and the run exits with status 0.

## Gotchas
- Zero repeated submissions means the API and Postgres were not killed while events arrived. Then the run proves nothing about intake.
- The clock runs 7,200 times faster, so retries and pauses take seconds.
