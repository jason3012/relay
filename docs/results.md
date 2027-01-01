# Measured results

Written by `make demo` and `make measure`. Don't edit it by hand. The raw numbers are in `results.json`.

The customers' endpoints do the counting, not Relay. All of it, including the senders and the endpoints, shares one computer, so these numbers describe this setup and not Relay's limit on real servers.

## Crashes and broken endpoints

20,000 events for 50 customers with 2 endpoints each, sent over 40 seconds so that every crash happens while events arrive. Waits run 7,200 times faster, so 5 days last 60 seconds. 2 to 4 workers.

| | |
|---|---|
| Events sent and confirmed | 20,000 |
| Submissions repeated during crashes | 368 |
| Deliveries expected | 40,000 |
| Delivered | 37,600 |
| Failed and kept for replay | 2,400 |
| Received more than once | 41 |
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
- 30 s: kill relay worker (4 processes)
- 35 s: the 14 endpoints come back
- 107 s: every delivery is accounted for

2027-01-01 21:34 UTC, commit 876134f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Deliveries per second

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 20 ms. 4 workers. Each number is the median of 3 rounds, with the lowest and highest in brackets. The other rows show what was busy and what was waiting during the rounds.

| | |
|---|---|
| Deliveries per second | 2884 (1040 to 3024) |
| CPUs in use, all of Docker | 6.3 of 8 (6.2 to 7.0) |
| CPUs in use, Postgres | 2.8 (2.7 to 5.0) |
| Schedulers working, of 2 | 0.8 (0.8 to 1.1) |
| Messages waiting in the queue, of at most 1,000 | 833 (688 to 929) |
| Time each worker spent picking up messages, mid-round | 100% (100 to 100) |
| Worker slots in use | 3% (2 to 4) |

2027-01-01 21:36 UTC, commit 876134f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Delivery latency

100 events a second for 40 seconds, for 50 customers with 2 endpoints each. Endpoints answer within 20 ms, which is included. 2 workers.

| | |
|---|---|
| half are faster than | 59 ms |
| 95% are faster than | 105 ms |
| 99% are faster than | 112 ms |

2027-01-01 21:40 UTC, commit 876134f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Effect of broken endpoints on healthy ones

100 events a second for 30 seconds, for 50 customers with 2 endpoints each. In every second round, 10 customers' endpoints are broken: half answer 500 and half never answer. Only the 40 healthy customers are measured. 2 workers. Each number is the median of 5 rounds, with the lowest and highest in brackets, because one short stall of a shared computer can decide the slowest 1% of a round.

| | |
|---|---|
| All endpoints healthy: half are faster than | 57 ms (56 to 58) |
| All endpoints healthy: 95% are faster than | 102 ms (102 to 104) |
| All endpoints healthy: 99% are faster than | 111 ms (109 to 112) |
| 20% of endpoints broken: half are faster than | 56 ms (52 to 58) |
| 20% of endpoints broken: 95% are faster than | 100 ms (98 to 102) |
| 20% of endpoints broken: 99% are faster than | 109 ms (106 to 112) |

2027-01-01 21:40 UTC, commit 876134f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Autoscaling speed

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each.

| | |
|---|---|
| Burst to 6 workers ready | 16 s |
| Burst to 8 workers ready | 31 s |
| Last delivery to 1 worker | 48 s |

2027-01-01 21:46 UTC, commit 876134f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.
