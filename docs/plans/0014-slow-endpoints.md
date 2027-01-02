# Plan: many slow endpoints (#14)

**Goal:** endpoints that answer, but slowly, must not delay healthy ones for as long as their traffic lasts. No delivery is lost, and every slow endpoint gets its turn. A sudden burst from slow endpoints that Relay has never seen can still cause a short delay, which is measured and published.

Approved by `master-reviewer` on 2027-01-01, with changes that are included here. The decisions and their reasons are at the end.

## The problem, measured on `main`

`relaydemo run slow` at commit `08cdaed`, whose product code is that of `main`: one worker, healthy deliveries only. Each number is the median of five rounds, with the lowest and highest in brackets. No delivery was lost, slow ones included.

| Case | Half are faster than | 95% are faster than | 99%, first 5 seconds only | Slowest |
|---|---|---|---|---|
| None slow | 51 ms (49 to 56) | 77 ms (74 to 317) | 92 ms (87 to 465) | 692 ms (129 to 5,054) |
| 26 slow | 2,324 ms (2,323 to 2,337) | 4,364 ms (4,308 to 4,422) | 2,689 ms (2,687 to 2,700) | 6,249 ms (6,228 to 6,286) |
| 100 slow | 40,707 ms (40,669 to 40,956) | 71,614 ms (71,135 to 71,960) | 17,501 ms (17,484 to 17,648) | 72,776 ms (72,207 to 73,044) |
| Burst to 100 slow | 11,047 ms (10,914 to 11,321) | 23,665 ms (22,095 to 23,763) | 24,993 ms (23,416 to 25,021) | 25,023 ms (23,444 to 25,065) |

One endpoint may hold 10 requests, and a worker has 200 slots. Twenty endpoints that take seconds to answer can fill a worker. They are never paused, because they succeed.

## Design

| Part | Protects against | Where |
|---|---|---|
| 1. Notice slowness while the request runs | An endpoint that takes 15 s going unnoticed for 15 s | Worker |
| 2. One cap for all slow endpoints together | Slow endpoints filling the queue and the workers for as long as their traffic lasts | `QueueDue`, and again in `Claim` |
| 3. Long requests leave the quick slots | The first seconds, when nobody has been seen to be slow yet | Worker |

All three are needed. Without the cap, the second set of slots fills too. Without the check in `Claim`, up to 1,000 deliveries that are already queued still start. Without part 3, the first 200 slow requests keep every slot until they end.

### State

```sql
-- 0004_slow.sql
ALTER TABLE endpoints
    ADD COLUMN quick_needed int NOT NULL DEFAULT 0 CHECK (quick_needed >= 0),
    ADD COLUMN slow_turn_at timestamptz;
```

- `quick_needed` is how many quick answers an endpoint still owes before it counts as quick again. Zero is a quick endpoint, above zero is a slow one. A flag and a counter could contradict each other. One number can't.
- `slow_turn_at` is when the endpoint last had a turn. The slow endpoint that has waited longest for one goes first.

### Rules, in `internal/health`

`Report` gains `Took` and `OthersSlow`, and `State` gains `QuickNeeded`. The package still has no clock and no database.

- `Took` of 1 second or more: `QuickNeeded = 10`. This is real time. `clockSpeed` doesn't change it.
- Less than 1 second, and `QuickNeeded > 0`: one less. The last step to 0 waits while `OthersSlow` is true, which means another request to this endpoint has already run for a second.
- On reaching 0, `Allowance = 2`, unless it is already 1 or 2, or the endpoint's limit is 2 or less. It then grows by one with each success, as after a pause. Otherwise many endpoints could recover and refill the workers in the same moment.
- Success or failure makes no difference here. A quick 500 is quick, and pausing handles it.
- An unknown outcome never reaches these rules, as today.
- These rules run in `After`, around both existing paths. `afterSuccess` builds a new `State` and would otherwise wipe `QuickNeeded` at the first quick answer.
- Enabling a disabled endpoint keeps `quick_needed`. Being enabled says nothing about speed.

### Part 1: noticing

The worker that sends a request starts a 1 second timer. If it fires first:

```sql
UPDATE endpoints SET quick_needed = 10 WHERE id = $1 AND quick_needed < 10
```

**The order matters: save the mark, then free the slot.** A freed slot is filled at once, and `Claim` would still see a quick endpoint. The call gets 1 second. If it fails, the request moves anyway, and `Finish` marks the endpoint later. A timeout here must not call `DropIfFrozen`: 200 timers can wait for 10 connections, and that would close them all.

The scheduler can't do this. A killed worker leaves up to 200 attempts that look as if they are running until the lease ends, and the scheduler would mark 200 healthy endpoints as slow after every crash. A dead worker can't fire a timer.

`Finish` passes `Took`. Its fast path, which skips the endpoint's row, is used only when the attempt was quick and the row has `quick_needed = 0`. Otherwise it locks the row as it does now, sets `quick_needed` and `slow_turn_at = now()` in the `UPDATE` it already makes, and reads `OthersSlow` with the lock:

```sql
EXISTS (SELECT FROM deliveries d JOIN attempts a ON a.id = d.attempt_id
        WHERE d.endpoint_id = $1 AND d.state = 'sending' AND d.id <> $2
          AND a.started_at <= clock_timestamp() - interval '1 second')
```

`deliveries_active` finds those rows, at most `endpointLimit` of them. Attempts of a dead worker can delay recovery here by up to 30 seconds. They can't mark anything.

### Part 2: the cap

`slowLimit` is the most deliveries that are queued or sending for all slow endpoints together. The choosing part of `QueueDue`, where `$1` is the queue cap, `$2` the endpoint limit and `$4` `slowLimit`:

```sql
WITH active AS (
	SELECT endpoint_id, count(*) AS n FROM deliveries
	WHERE state IN ('queued', 'sending') GROUP BY endpoint_id
), ready AS (
	SELECT e.id, e.quick_needed > 0 AS slow, e.slow_turn_at, coalesce(active.n, 0) AS active, CASE
		WHEN e.pauses > 0 THEN 1
		WHEN e.allowance > 0 THEN least(e.allowance, $2)
		ELSE $2 END AS allowed
	FROM endpoints e LEFT JOIN active ON active.endpoint_id = e.id
	WHERE e.disabled_at IS NULL AND (e.resume_at IS NULL OR e.resume_at <= now())
), due AS NOT MATERIALIZED (
	SELECT next.id, next.due_at, next.turn, ready.slow, ready.slow_turn_at
	FROM ready CROSS JOIN LATERAL (
		SELECT id, due_at, active + row_number() OVER (ORDER BY due_at, id) AS turn
		FROM deliveries
		WHERE endpoint_id = ready.id AND state = 'waiting' AND due_at <= now()
		ORDER BY due_at, id
		LIMIT greatest(0, allowed - active)
	) next
), slow AS MATERIALIZED (
	SELECT id, due_at, turn FROM due WHERE slow
	ORDER BY turn, slow_turn_at NULLS FIRST, due_at, id
	LIMIT greatest(0, $4 - (
		SELECT coalesce(sum(active.n), 0) FROM active JOIN endpoints e ON e.id = active.endpoint_id
		WHERE e.quick_needed > 0))
), chosen AS MATERIALIZED (
	SELECT id FROM (
		SELECT id, due_at, turn FROM slow
		UNION ALL
		SELECT id, due_at, turn FROM due WHERE NOT slow
	) every
	ORDER BY turn, due_at
	LIMIT greatest(0, $1 - (SELECT count(*) FROM deliveries WHERE state = 'queued'))
)
```

- The count covers paused and disabled slow endpoints too. Their requests may still be running.
- **Fairness:** every slow endpoint gets its first slot before any gets a second. Among those, the one served longest ago goes first, however old the others' deliveries are. A healthy endpoint with one slow answer therefore waits one rotation, not behind hours of backlog.
- A paused slow endpoint's test delivery is its first turn, so it is served like the rest.
- Both `MATERIALIZED` words are needed, for the reason in `lessons.md`.

`Claim` already sends a delivery back to waiting when its endpoint was paused after queuing. It gets one more reason. That statement has one parameter today, so `slowLimit` is `$2`:

```sql
OR e.quick_needed > 0 AND (
    SELECT count(*) FROM deliveries s JOIN endpoints se ON se.id = s.endpoint_id
    WHERE s.state = 'sending' AND se.quick_needed > 0) >= $2
```

Postgres runs that count only if the batch holds a slow endpoint. A returned delivery gets a new due time, but its endpoint keeps its place, because `slow_turn_at` doesn't change. Returned deliveries don't bounce, because `QueueDue` queues them again only when there is room.

**What the cap doesn't stop:** requests that started before their endpoint was marked. One worker can have up to 400 of those, 200 in each set of slots. Workers that claim at the same moment can also each start one batch of 10 too many.

**Size:** half of `worker.minReplicas * worker.concurrency`, which is 100 by default. Only the smallest number of workers is certain to exist. The chart keeps the default below half of `queueCap` and at least 1, counting `minReplicas: 0` as one worker. It refuses an explicit `slowLimit` above the default or below 1. The scheduler and the worker both read it as `RELAY_SLOW_LIMIT`, which is 100 when unset.

**Cost:** with answers after 5 seconds, 100 at once is about 20 slow deliveries a second, for all slow endpoints together. Their backlog waits in Postgres, so KEDA doesn't add workers for it. Raising `minReplicas` raises the cap.

### Part 3: long requests leave the quick slots

No cap helps before the first second has passed. So each worker gets a second set of slots, as large as the first. When the 1 second timer fires, the request moves there and frees its quick slot. If the second set is full, it waits for a place or for its own end, whichever comes first. The worker receives messages only for free quick slots, as now.

One goroutine owns the slot. It runs the request in a child, and waits for the timer, a place in the second set, or the result. A slot therefore can't be freed twice.

**What remains:** a worker's second set fills if more than 200 slow requests, to endpoints not yet known to be slow, start before the marks act. Healthy deliveries then wait until some of those requests end, up to 15 seconds. Slow deliveries that were already queued must also be picked up and returned first. The burst case below measures this.

## Old and new processes together

- The migration runs before any new process starts. Old processes ignore the columns.
- An old scheduler with a new worker: the scheduler queues slow deliveries over the cap, and the worker returns them, again and again until the scheduler is replaced. That costs work and loses nothing.
- A new scheduler with an old worker: the cap holds for endpoints already marked. The old worker marks none.
- An old worker finishes a quick delivery without lowering `quick_needed`. The endpoint stays slow a little longer.
- Going back to the old version is safe. The columns are ignored.

## First promise

Nothing here ends a delivery. The only transition used is queued to waiting, in `Claim`, which exists today. A crash between any two steps leaves the delivery waiting, queued or sending, and all three are already recovered.

## Shown to people

- `relay_slow_endpoints`, and a dashboard panel with it. It is separate from `relay_endpoints`, because a slow endpoint is also enabled or paused.
- `relay_worker_sending` gets a label for the set of slots. The dashboard's and the throughput script's "slots in use" count only the quick set.
- README: the known limit is rewritten. It says what the burst case measured, that answers just under 1 second count as quick, that one slow answer is enough to be treated as slow, and that silent endpoints take longer to reach the 10 failures that pause them.
- Glossary: "Slow endpoint". ADR 0003: one cap for all slow endpoints.

## Proof

Every test is seen failing first. Then each rule is broken on purpose, and a test must notice.

| Test | Level |
|---|---|
| Slow after one answer of 1 s. Quick again after 10 in a row, not while another runs long, and then gradual. One slow answer restarts the count. Quick failures count as quick | `health` |
| The count survives a pause, a hold and resuming. Endpoint limits of 1 and 2. An allowance above 2 drops to 2 | `health` |
| The cap holds over many slow endpoints, and quick ones still get their full limit. Also with two schedulers and with stale statistics | `store` |
| With more slow endpoints than the cap and hour-old backlogs, one fresh delivery is served within one rotation. A paused one gets its test | `store` |
| `Claim` returns deliveries over the cap, and the endpoint keeps its place. Two workers claiming together overshoot by at most one batch each | `store` |
| A dead worker's attempts mark nothing, and their share of the cap comes back | `store` |
| Enabling keeps the mark | `store` |
| An endpoint is marked while its request still runs, and before its slot is freed | real processes |
| A moved request frees exactly one slot, also when the second set was full or the mark failed. Under `-race` | `worker` |
| A stopped worker finishes requests that have moved | real processes |
| One worker with 8 slots, 8 endpoints that answer after 5 s, a 6 s timeout, an 8 s lease and a slow limit of 4: a healthy endpoint is served within 2 s, from the first moment and later | real processes |
| The chart's default, its clamp, a smaller override, and refused ones | `helm template` in `ci.yml` |

**Measurement:** `relaydemo run slow`, one worker, five rounds of each case. Workers from the round before are gone before the next one starts.

| Case | The other 100 endpoints |
|---|---|
| None slow | All answer within 20 ms |
| 26 slow | 26 take 5 s |
| 100 slow | All take 5 s, with a steady 300 deliveries a second |
| Burst | All take 5 s, with 10 deliveries each, sent at once |

- Healthy p50 and p95 of the median round stay within twice the case with none slow.
- The slowest 1% of healthy events from the first 5 seconds stays under 2 seconds in the two steady cases.
- The slowest delivery and the burst case are published, whatever they show. If the burst goes over 2 seconds, it goes back to `master-reviewer`.
- The last round with 100 slow waits for every slow delivery. Any failed, unexpected or wrongly signed delivery fails the scenario.
- The number of slow endpoints is recorded where none should be slow, and in the throughput rounds. It should be 0.
- Throughput stays within 2,697 to 3,220 a second. The scheduler's share of time is compared with `main`.
- **Memory:** 400 open requests with the largest event, 256 KB, in one worker, against its 512 MiB limit.

The case with none slow does more work than the others, because its other deliveries all complete. That makes its numbers slightly worse, and so favors the slow cases a little.

## Order of work

1. The corrected scenario alone, and five rounds on `main`'s product code.
2. Rules in `health`, and the migration.
3. Noticing, and `Finish`.
4. `QueueDue`, `Claim` and the setting. The first-moment test must still fail here.
5. The second set of slots. The same test passes.
6. Metrics, dashboard, ADR, glossary, README, chart checks.
7. Measurements, `verify-relay`, `qa`, `interrogate`, `review`, and the final decision.

## Decisions

| Question | Decision | Reason |
|---|---|---|
| Who notices slowness? | The worker | The scheduler would mark healthy endpoints after every crash |
| Second set of slots now, or only if needed? | Now | No cap acts on requests that already run. `main` shows 17.5 s |
| Which slow endpoint is next? | The one served longest ago | The oldest delivery first, as first planned, would put a healthy endpoint with one hiccup behind hours of backlog |
| Is one slow answer enough? | Yes, and healthy rounds must show none marked | Needing several gives slow endpoints more time in the quick slots |
| `Finish` for deleted endpoints | Left out | Nothing deletes endpoints yet. It belongs with the portal |
| One pull request? | Yes, in separate commits | Each part alone leaves the promise unproved |

**Rejected:** reserved slots for quick endpoints, a second queue, a larger second set (memory), treating new endpoints as slow until proven quick (healthy new ones would share the cap), and a limit per endpoint that shrinks as more are slow.

## Trial: cost of the queue query

10,000 endpoints, 1,000 of them slow, 10 deliveries due for each. Three runs, in milliseconds, for the choosing part without the update. Temporary database and an uncommitted script, on a computer that was also running the cluster.

| Query | Runs |
|---|---|
| Today | 133, 69, 66 |
| Window function, as first planned | 164, 137, 273 |
| `UNION ALL`, oldest first | 70, 71, 97 |
| `UNION ALL`, longest without a turn first (this plan) | 76, 67, 73 |

It also confirmed that Postgres skips the count in `Claim` when a batch has no slow endpoint. Of 1,000 slow endpoints, 50 had never been served and had the youngest deliveries. All 50 were in the next 100 chosen.

## Not done

The review skill's second opinion from another company's model, because it would send the code there and the owner has not asked for it. Its web search, because the plan adds no library or service.
