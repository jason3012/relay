# Measured results

Written by `make demo` and `make measure`. Don't edit it by hand. The raw numbers are in `results.json`.

The customers' endpoints do the counting, not Relay. All of it, including the senders and the endpoints, shares one computer, so these numbers describe this setup and not Relay's limit on real servers.

## Crashes and broken endpoints

20,000 events for 50 customers with 2 endpoints each, sent over 40 seconds so that every crash happens while events arrive. Waits run 7,200 times faster, so 5 days last 60 seconds. 2 to 4 workers.

| | |
|---|---|
| Events sent and confirmed | 20,000 |
| Submissions repeated during crashes | 135 |
| Deliveries expected | 40,000 |
| Delivered | 37,600 |
| Failed and kept for replay | 2,400 |
| Received more than once | 3 |
| **Lost** | **0** |

What happened:

- 0 s: 4 endpoints go down for good
- 0 s: 2 endpoints stop answering for good
- 0 s: the burst begins
- 4 s: 14 more endpoints go down
- 6 s: kill relay worker (2 processes)
- 9 s: kill relay scheduler (2 processes)
- 12 s: kill elasticmq (1 process)
- 16 s: kill postgres (50 processes)
- 24 s: kill relay api (2 processes)
- 30 s: kill relay worker (2 processes)
- 35 s: the 14 endpoints come back
- 115 s: every delivery is accounted for

2027-01-01 23:05 UTC, commit 4dfb3d4. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Deliveries per second

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 20 ms. 4 workers. Each number is the median of 3 rounds, with the lowest and highest in brackets. The other rows show what was busy and what was waiting during the rounds. Postgres counts its empty tables just before each round, which is the worst case for its query plans.

| | |
|---|---|
| Deliveries per second | 3063 (2697 to 3220) |
| CPUs in use, all of Docker | 6.4 of 8 (6.4 to 6.5) |
| CPUs in use, Postgres | 2.7 (2.7 to 2.8) |
| Schedulers working, of 2 | 0.8 (0.8 to 0.9) |
| Messages waiting in the queue, of at most 1,000 | 888 (540 to 898) |
| Time each worker spent receiving messages from the queue, mid-round | 31% (31 to 34) |
| Time each worker spent claiming deliveries in Postgres, mid-round | 42% (38 to 42) |
| Time each worker spent deleting messages from the queue, mid-round | 27% (26 to 28) |
| Worker slots in use | 5% (4 to 6) |

2027-01-01 23:07 UTC, commit 4dfb3d4. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Delivery latency

100 events a second for 40 seconds, for 50 customers with 2 endpoints each. Endpoints answer within 20 ms, which is included. 2 workers.

| | |
|---|---|
| half are faster than | 54 ms |
| 95% are faster than | 100 ms |
| 99% are faster than | 108 ms |

2027-01-01 23:10 UTC, commit 4dfb3d4. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Effect of broken endpoints on healthy ones

100 events a second for 30 seconds, for 50 customers with 2 endpoints each. In every second round, 10 customers' endpoints are broken: half answer 500 and half never answer. Only the 40 healthy customers are measured. 2 workers. Each number is the median of 5 rounds, with the lowest and highest in brackets, because one short stall of a shared computer can decide the slowest 1% of a round.

| | |
|---|---|
| All endpoints healthy: half are faster than | 52 ms (52 to 61) |
| All endpoints healthy: 95% are faster than | 98 ms (98 to 140) |
| All endpoints healthy: 99% are faster than | 107 ms (105 to 329) |
| 20% of endpoints broken: half are faster than | 55 ms (52 to 58) |
| 20% of endpoints broken: 95% are faster than | 101 ms (98 to 151) |
| 20% of endpoints broken: 99% are faster than | 114 ms (105 to 397) |

2027-01-01 23:11 UTC, commit 4dfb3d4. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Effect of many slow endpoints on healthy ones

For 30 seconds, 60 events a second for 40 healthy customers and 150 a second for 50 others, with 2 endpoints each. All answer within 20 ms, or some of the others take 5 seconds, and get more than they can take. In the burst, the others get 500 events at once instead, which is 10 deliveries for each endpoint. Only the 40 healthy customers are measured. 1 worker. Each number is the median of 5 rounds, with the lowest and highest in brackets. The rows for the first 5 seconds show what happens while Relay finds out who is slow. The rounds with no endpoint slow do the most work, because all their deliveries finish.

| | |
|---|---|
| 100 endpoints slow: deliveries lost, slow ones included | 0 of 12600 |
| Burst to 100 slow endpoints: deliveries lost, slow ones included | 0 of 4600 |
| No endpoint slow: endpoints taken for slow by mistake, of 180 | 0 (0 to 0) |
| No endpoint slow: half are faster than | 52 ms (47 to 56) |
| No endpoint slow: 95% are faster than | 94 ms (88 to 102) |
| No endpoint slow: 99% are faster than | 108 ms (102 to 117) |
| No endpoint slow: slowest delivery | 141 ms (115 to 244) |
| No endpoint slow, first 5 seconds: half are faster than | 52 ms (49 to 60) |
| No endpoint slow, first 5 seconds: 95% are faster than | 96 ms (91 to 104) |
| No endpoint slow, first 5 seconds: 99% are faster than | 108 ms (101 to 124) |
| 26 endpoints slow: half are faster than | 51 ms (46 to 54) |
| 26 endpoints slow: 95% are faster than | 95 ms (91 to 100) |
| 26 endpoints slow: 99% are faster than | 110 ms (106 to 128) |
| 26 endpoints slow: slowest delivery | 155 ms (135 to 243) |
| 26 endpoints slow, first 5 seconds: half are faster than | 51 ms (46 to 55) |
| 26 endpoints slow, first 5 seconds: 95% are faster than | 93 ms (90 to 98) |
| 26 endpoints slow, first 5 seconds: 99% are faster than | 105 ms (102 to 112) |
| 100 endpoints slow: half are faster than | 47 ms (45 to 58) |
| 100 endpoints slow: 95% are faster than | 96 ms (87 to 525) |
| 100 endpoints slow: 99% are faster than | 380 ms (330 to 940) |
| 100 endpoints slow: slowest delivery | 491 ms (454 to 1295) |
| 100 endpoints slow, first 5 seconds: half are faster than | 52 ms (50 to 60) |
| 100 endpoints slow, first 5 seconds: 95% are faster than | 368 ms (359 to 436) |
| 100 endpoints slow, first 5 seconds: 99% are faster than | 455 ms (421 to 479) |
| Burst to 100 slow endpoints: half are faster than | 51 ms (45 to 53) |
| Burst to 100 slow endpoints: 95% are faster than | 153 ms (113 to 243) |
| Burst to 100 slow endpoints: 99% are faster than | 1210 ms (1123 to 1301) |
| Burst to 100 slow endpoints: slowest delivery | 1398 ms (1352 to 1473) |
| Burst to 100 slow endpoints, first 5 seconds: half are faster than | 67 ms (61 to 72) |
| Burst to 100 slow endpoints, first 5 seconds: 95% are faster than | 1240 ms (1177 to 1321) |
| Burst to 100 slow endpoints, first 5 seconds: 99% are faster than | 1360 ms (1293 to 1451) |

2027-01-02 01:29 UTC, commit a342c71. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Memory of a worker with every slot in use

500 endpoints that Relay has never seen take 5 seconds to answer. Each gets one event of 250 KB, close to the largest allowed, all at once. 1 worker, started just before. Each number is the median of 3 rounds, with the lowest and highest in brackets. The memory is the most that Linux counted for the worker, which is what its limit applies to.

| | |
|---|---|
| Requests open at once, of at most 400 | 400 (400 to 400) |
| Most memory used, of 512 MiB | 298 MiB (287 to 298) |

2027-01-02 19:57 UTC, commit 08732ce with uncommitted changes. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Autoscaling speed

80,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each. Each number is the median of 3 rounds, with the lowest and highest in brackets.

| | |
|---|---|
| From the burst to 8 workers ready | 30 s (16 to 36) |
| From the last delivery to 1 worker | 57 s (45 to 69) |

2027-01-01 23:26 UTC, commit ec10f47. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.
