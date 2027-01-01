# Overview

Relay delivers webhooks. One application sends it events, and it delivers each one to the endpoints of the customer the event names. It is a solo project that runs entirely on a laptop.

Two promises shape the design:

1. **An accepted event is never lost.** Intake saves the event and its deliveries in one Postgres transaction before confirming. SQS only signals that a delivery is ready, so losing the queue loses nothing. See [ADR 0001](../adr/0001-postgres-is-the-record-sqs-only-signals.md).
2. **A broken endpoint never slows a healthy one.** Per-endpoint limits apply before anything is queued, and endpoints that keep failing are paused.

The exact rules for retries, pausing, "retry later" and replay are in the [brief](../brief.md).

## Order of work

Core, in six milestones: intake, delivery, URL safety, isolation, running it on Kubernetes, and the measured demo. The owner reviews the core before any expanded feature starts. Progress is tracked in GitHub issues.
