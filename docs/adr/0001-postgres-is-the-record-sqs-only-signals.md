# Postgres is the record; SQS only signals ready work

Relay must never lose an accepted event, and SQS can delay a message by at most 15 minutes while retries wait up to 10 hours. Postgres therefore holds the only official record of events, deliveries, attempts and next retry times. Intake commits an event and its deliveries in one transaction before confirming. An SQS message means only "this delivery is ready now", and losing one, or the whole queue, loses no event.

## Considered options

- **SQS delays for short waits, Postgres for long ones.** Fewer database writes, but two retry mechanisms to keep correct and more gaps for an event to fall through.

## Consequences

- **The scheduler caps how much is queued.** The backlog waits in Postgres, not SQS. Without a cap, messages would wait long enough to look lost and be queued again, adding to the backlog that delayed them.
- **Workers claim a delivery when they start it, not when it is queued.** A message whose delivery has already been claimed, finished or rescheduled is stale, and the worker skips it.
- **Per-endpoint limits apply before queuing.** A slow endpoint cannot fill the capped queue or occupy every worker. Its excess deliveries wait in Postgres.
- **Autoscaling sees only the capped queue.** The cap must be larger than the queue length that triggers the maximum worker count, or autoscaling will never reach it.
- **A worker can crash after sending but before recording the result.** The delivery is sent again with the same message ID. This is the accepted at-least-once duplicate, and a test must kill a worker at exactly this point.
- **Throughput is limited where workers pick up messages.** A worker receives, claims and deletes one batch of ten before it starts the next. `make measure` shows workers doing that nearly all the time, while the queue is almost full and few of their slots are used. `make measure` also splits that time between the queue and Postgres, where the claim is a transaction. Neither one takes nearly all of it. How much a busy computer adds has not been measured.
