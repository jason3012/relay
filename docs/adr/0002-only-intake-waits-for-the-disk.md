# Only intake waits for the disk

Postgres normally confirms a commit after writing it to disk, and with many small commits that wait limits throughput. The API keeps it, because a confirmed event must survive a Postgres crash. Workers and the scheduler do without it (`synchronous_commit = off`).

## Consequences

- If Postgres crashes, it can forget up to about the last second of claims and results. Those deliveries are found again and sent again, with the same message ID. So a Postgres crash causes more duplicates, and still loses no event.
- Postgres always keeps commits in order, so a crash never leaves a later change without an earlier one.
- Every call that confirms something to a person or an application, including replay, enable and disable, belongs in the API process, which uses `store.Open`.
