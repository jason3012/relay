# Slow endpoints share one cap, and long requests leave the quick slots

An endpoint that answers after seconds is never paused, because it succeeds. Enough of them used to hold every request a worker can have in progress, and healthy deliveries waited behind them. The limit for each endpoint doesn't help, because it doesn't see the others.

So an endpoint becomes slow after one answer that takes a second. All slow endpoints together may have only `slowLimit` deliveries queued or in progress. Ten quick answers in a row end that. Nobody knows that a request is slow during its first second, so each worker also has a second set of slots, and a request moves there after that second.

## Considered options

- **Reserve worker slots for quick endpoints.** Workers would receive messages for slow endpoints, find no slot, and return them, which wastes the step that limits throughput.
- **A separate queue for slow endpoints.** A delivery could then be in either queue, and crash recovery would have to look in both.
- **Only the second set of slots, without a cap.** Lasting slow traffic fills the second set too, and then the first.
- **Serve the oldest delivery first.** An endpoint with one slow answer would wait behind hours of other endpoints' backlog. The slow endpoint whose last turn was longest ago goes first instead.

## Consequences

- With answers after 5 seconds and the default of 100, all slow endpoints together get about 20 deliveries a second. Their backlog waits in Postgres, so autoscaling doesn't react to it. Raising `worker.minReplicas` raises the cap.
- The cap can't stop requests that started before their endpoint was marked. If more of those start than the second set holds, healthy deliveries wait until some of them end.
- The worker marks the endpoint before it frees the quick slot. The other way round, the endpoint's next delivery could take the freed slot unnoticed.
- An endpoint that always answers just under a second counts as quick.
- A worker can have twice `worker.concurrency` requests open, and needs the memory for them.
