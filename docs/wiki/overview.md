# Overview

Relay delivers webhooks. One application sends it events, and it delivers each one to the endpoints of the customer the event names. It is a solo project that runs entirely on a laptop.

Two promises shape the design:

1. **An accepted event is never lost.** Intake saves the event and its deliveries in one Postgres transaction before confirming. SQS only signals that a delivery is ready, so losing the queue loses nothing. See [ADR 0001](../adr/0001-postgres-is-the-record-sqs-only-signals.md).
2. **A broken endpoint never slows a healthy one.** Per-endpoint limits apply before anything is queued, endpoints that keep failing are paused, and slow endpoints share one limit. See [ADR 0003](../adr/0003-slow-endpoints-share-one-cap.md).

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

1. **Many slow endpoints** (issue #14). Built: one shared limit, and separate slots for long requests.
2. **Two simulated regions.** They close the largest hole in the first promise: a single Postgres disk.
3. **Fixed outbound addresses.** Each region needs its own.
4. **Customer portal.**
5. **Payload transformations.** Customers need the portal to edit their code.

Then the stretch goals in the brief. Progress is tracked in GitHub issues.
