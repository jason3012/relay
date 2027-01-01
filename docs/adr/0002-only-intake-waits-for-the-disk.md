# Only intake waits for the disk

Postgres normally confirms a commit after writing it to disk, and with many small commits that wait limits throughput. The API keeps it, because a confirmed event must survive a Postgres crash. Workers and the scheduler do without it (`synchronous_commit = off`).

## Consequences

- If Postgres crashes, it can forget up to about the last second of claims and results. Those deliveries are found again and sent again, with the same message ID. So a Postgres crash causes more duplicates, and still loses no event.
- If the forgotten result belonged to the eighth attempt, no attempts are left. The delivery goes to the failed list although the endpoint may have received it, and can be replayed.
- The API can show a result that a crash then undoes, such as "succeeded" going back to "sending".
- A crash can also forget an attempt's ID, which the next attempt then gets. An attempt is therefore recognized by its ID and its start time together. Otherwise a late result from the forgotten attempt could be recorded on the new one.
- Postgres always keeps commits in order, so a crash never leaves a later change without an earlier one.
- Every call that confirms something to a person or an application, including replay, enable and disable, belongs in the API process, which uses `store.Open`.
