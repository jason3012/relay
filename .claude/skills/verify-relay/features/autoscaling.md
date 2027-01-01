# Autoscaling

Workers are added when messages wait in the queue, and removed when it is empty.

## Sub-features
- 1 to 8 workers, aiming for 50 queued messages each.

## How to get to it (user POV)
The worker count on the dashboard.

## Driving it with relaydemo
`go run ./cmd/relaydemo run autoscaling`. Proof: it reaches 8 workers, loses nothing, and returns to 1.

## Gotchas
- It takes several minutes, because Kubernetes removes workers slowly on purpose.
- KEDA sees only the queue. The chart refuses a `queueCap` too small to ask for every worker.
