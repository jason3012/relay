# Wiki log

## [2026-12-31] ingest | Kickoff interview, glossary and ADR 0001

## [2026-12-31] ingest | ADR 0002, and lessons from the milestone 1 to 4 reviews

## [2027-01-01] ingest | Core finished: results, README, and lessons from measuring

## [2027-01-01] lint | Overview now says where to find things and that the core is built

## [2027-01-01] decision | Master review of the core: change, then close

- The code meets the brief. The demo left unsafe settings behind, a "measured" claim had no measurement, and a bad isolation result was left out. All are corrected.
- Next come many slow endpoints, then two regions, fixed addresses, the portal and transformations. The portal is not first, because it would let customers add endpoints before many slow ones are handled.
- Two regions will be one active and one standby. Two active ones would weaken both promises.

## [2027-01-01] decision | Final review of the core corrections

- It found that a closed terminal could still leave the private-address exception on, and that "not Postgres" was not proved. Both are corrected.
- Order: the slow throughput rounds (#15), then many slow endpoints (#14), then picking up several batches (#16), each on its own. An unexplained slowdown would make the measurements for #14 unreliable.

## [2027-01-01] ingest | Cause of the slow throughput rounds (#15)

- Postgres counted empty tables just before a burst. It now checks every 5 seconds, and every measurement starts from that worst case.
- Pickup time is now split into receiving, claiming and deleting.

## [2027-01-01] decision | Merge the fix for the slow rounds, and the design for slow endpoints (#14)

- Three slow isolation rounds did not block the merge. Queue steps slowed together with Postgres steps, so the new setting is an unlikely cause.
- The README doesn't warn people with their own Postgres, because nobody has seen the fault without emptied tables.
- Slow endpoints will share one cap, set in `QueueDue`. Reserved worker slots would waste pickup time, and separate queues would complicate crash recovery.
- A limit on endpoints per customer is a separate change, due before the portal.

## [2027-01-01] decision | Plan for many slow endpoints approved with changes (#14)

- The worker notices slowness, not the scheduler. After a crash, the scheduler would take a dead worker's requests for slow ones and mark up to 200 healthy endpoints.
- Each worker gets a second set of slots from the start. No cap can act on requests that already run.
- The slow endpoint served longest ago goes next. The oldest delivery first would put a healthy endpoint with one hiccup behind hours of backlog.
- The measurement gained a sudden burst, the slowest delivery, and a wait for every slow delivery. Old workers are now gone before the next round starts.
- The plan is in `docs/plans/0014-slow-endpoints.md`.
