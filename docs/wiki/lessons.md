# Lessons

Bugs from building the core that were hard to find or easy to repeat.

## Postgres

- **A limit inside a CTE can be ignored.** Postgres may run the CTE again for each row it updates. `AS MATERIALIZED` makes it choose once. Without it, the queue cap failed under one query plan only.
- **An index must match both the filter and the sort.** After a large replay every delivery is due at the same moment, and sorting them stalled queuing for everyone. The index on waiting deliveries therefore ends in `id`.
- **Counting work in progress needs its own index.** Otherwise it reads the whole history, and gets slower as Relay runs.
- **`FOR UPDATE` on an endpoint blocks intake.** New deliveries refer to the endpoint and need a light lock on it. `FOR NO KEY UPDATE` lets them through.
- **Lock in one order everywhere:** the endpoint, then its deliveries by ID. Every deadlock found so far broke this rule.

## Crashes and networks

- **Postgres can give out the same ID twice after a crash**, if the first use never reached the disk. IDs from fast commits don't prove who owns something. Attempts are checked by ID and start time.
- **A frozen connection is worse than a closed one.** Nothing reports an error, so every database and queue call has a deadline.
- **SQS hides a message that was handed to a dead worker.** A short visibility timeout brings it back quickly. Claims in Postgres prevent it from being sent twice.
- **A late success proves little.** A request that began before a pause can succeed during it. It must not end the pause.

## Isolation

- **Per-endpoint limits protect the queue, not the workers.** Ten endpoints that never answered held 10 requests each, which was every slot two workers had. 5% of healthy deliveries then took over 10 seconds. Requests mostly wait, so each worker now has 200 slots instead of 50, and healthy deliveries barely notice. The measurement found this. No test had.
- **Success can be the problem.** Endpoints that answered after 5 seconds were never paused, because they succeeded. With 100 of them, the typical healthy delivery took 41 seconds. They now share one limit.
- **A limit acts only on what it can still stop.** The shared limit can't end requests that already run, and nobody knows a request is slow until it is. Each worker therefore has separate slots for long requests.

## Tests

- **Break the rule on purpose.** Twelve isolation rules were broken one at a time to check that a test noticed. One test did not.
- **Hold a transaction open to test a race.** That gives the same result every time. Hoping two goroutines meet does not.
- **Check that a crash test crashes during the work.** The demo's first version sent every event before Postgres and the API were killed, so it proved nothing about intake. Zero repeated submissions was the clue.

- **One short round says little about the slowest 1%.** With nothing broken, it ranged from 113 to 451 ms between rounds, because one stall of a shared laptop can decide it. Isolation is therefore measured in several pairs of rounds, and reported with its range.
- **Record the bad result too.** The first official run (commit `5c1b32b`) had a slowest 1% of 1,036 ms with broken endpoints, against 176 ms with none. Apart from two added metrics, Relay itself did not change before the published run, only the measuring did. Published rounds with broken endpoints have since ranged from 89 to 397 ms, and one round with nothing broken reached 329 ms. In the last three of those rounds, steps that never touch Postgres slowed at the same moment as those that do. That points to the whole computer stalling, but the cause was never found.
- **Say "measured" only when a script measured it.** ADR 0001 claimed it for Postgres as the throughput limit, and nothing had. Measuring then showed where work waits, which is the step where workers pick up messages. That step includes a Postgres transaction, so Postgres may still be the cause.
- **A busy part is not proof of the limit.** The scheduler was busy too. Where work waited said more: the queue was full and the slots behind it were idle. That finds the slow step, not the reason it is slow.
- **Leave the system as safe as you found it.** The demo used to leave the private-address exception on and the clock 7,200 times too fast. It now puts the normal settings back, also when it is stopped. A closed terminal kills Helm halfway, and Helm then refuses every change until `scripts/unstick.sh` has rolled it back.
- **Repeat rounds to see what one round hides.** One throughput round in three ran at about a third of the normal speed, and single runs never showed it.
- **Postgres plans by its last row count, which can be badly out of date.** That was the cause of those slow rounds (issue #15). Each round empties the tables. When Postgres happened to count them while empty, every plan looked equally cheap, and it read whole tables or the wrong index until it counted again, up to a minute later. Checking every 5 seconds (`autovacuum_naptime`) fixes it. `make measure` shows that, because every round now starts from this case. The rest comes from trials with uncommitted scripts: forbidding full reads, or planning every query anew, still gave a slow round, and after 100 earlier events two bursts with each setting ran at normal speed.
- **Make chance happen on purpose.** Six ordinary rounds showed nothing. Forcing the count at a chosen moment showed the fault every time, and the measurement now does that before each round.
- **A burst must outlast what it measures.** Once delivery got steadier, 40,000 events were finished before the eighth worker was needed, and the autoscaling measurement failed. It now sends 80,000.
- **Start each round with fresh workers.** Requests left from the round before held slots, and one round with nothing slow had a median of 12.7 seconds. A rolling restart doesn't wait for the old pods to end, and SQS can still hand a message to a worker that was just killed.
- **A test's starting conditions are part of its claim.** The first-moment test failed when every slow endpoint already had a backlog, because that exceeds what the design promises in a worker with 8 slots. The test now starts with one delivery for each, and says so. The measured burst covers the other case at the real size.
- **Measure on a quiet computer.** A game running beside Docker once made a build that takes seconds hang for 45 minutes. Check `uptime` first.

## Cluster

- **KEDA resolves names from its own namespace**, so the queue's address needs the namespace in it.
- **KEDA only sees the queue.** The backlog waits in Postgres, so a small queue cap would stop scaling early. The chart refuses such settings.
