# Overview

Relay delivers webhooks. One application sends it events, and it delivers each one to the endpoints of the customer the event names. It is a solo project that runs entirely on a laptop.

Two promises shape the design:

1. **An accepted event is never lost.** Intake saves the event and its deliveries in one Postgres transaction before confirming. SQS only signals that a delivery is ready, so losing the queue loses nothing. See [ADR 0001](../adr/0001-postgres-is-the-record-sqs-only-signals.md).
2. **A broken endpoint never slows a healthy one.** Per-endpoint limits apply before anything is queued, and endpoints that keep failing are paused.

The exact rules for retries, pausing, "retry later" and replay are in the [brief](../brief.md).

## Where things are

| To understand | Read |
|---|---|
| The flow from event to delivery | The README, then `internal/store/deliveries.go`, which holds every state change |
| Pausing and disabling | `internal/health`, one function with no database or clock |
| URL safety | `internal/netguard`, which checks each connection |
| What survives which crash | ADRs 0001 and 0002, and `cmd/relay/*_test.go`, which kill real processes |
| How to prove that it works | The `verify-relay` skill |
| The numbers | `docs/results.md`, written by `make measure` |

## Order of work

The core is built and was accepted by the master reviewer on 2027-01-01, after corrections. What follows, in the order it chose:

1. **The slow throughput rounds** (issue #15), so that later measurements can be trusted.
2. **Many slow endpoints** (issue #14). They can still delay healthy ones, and the portal will let customers add endpoints themselves.
3. **Two simulated regions.** They close the largest hole in the first promise: a single Postgres disk.
4. **Fixed outbound addresses.** Each region needs its own.
5. **Customer portal.**
6. **Payload transformations.** Customers need the portal to edit their code.

Then the stretch goals in the brief. Progress is tracked in GitHub issues.
