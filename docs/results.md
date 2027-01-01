# Measured results

Written by `make demo` and `make measure`. Don't edit it by hand. The raw numbers are in `results.json`.

The customers' endpoints do the counting, not Relay. All of it, including the senders and the endpoints, shares one computer, so these numbers describe this setup and not Relay's limit on real servers.

## Crashes and broken endpoints

20,000 events for 50 customers with 2 endpoints each, sent over 40 seconds so that every crash happens while events arrive. Waits run 7,200 times faster, so 5 days last 60 seconds. 2 to 4 workers.

| | |
|---|---|
| Events sent and confirmed | 20,000 |
| Submissions repeated during crashes | 373 |
| Deliveries expected | 40,000 |
| Delivered | 37,600 |
| Failed and kept for replay | 2,400 |
| Received more than once | 43 |
| **Lost** | **0** |

What happened:

- 0 s: 4 endpoints go down for good
- 0 s: 2 endpoints stop answering for good
- 0 s: the burst begins
- 4 s: 14 more endpoints go down
- 6 s: kill relay worker (2 processes)
- 9 s: kill relay scheduler (1 process)
- 12 s: kill elasticmq (1 process)
- 16 s: kill postgres (50 processes)
- 24 s: kill relay api (2 processes)
- 30 s: kill relay worker (2 processes)
- 35 s: the 14 endpoints come back
- 115 s: every delivery is accounted for

2027-01-01 20:27 UTC, commit e2e277f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 3 other containers running.

## Deliveries per second

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 20 ms. 4 workers.

| | |
|---|---|
| Deliveries per second, median | 2,364 |
| Deliveries made | 80,000 |

2027-01-01 20:30 UTC, commit e2e277f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 3 other containers running.

## Delivery latency

100 events a second for 40 seconds, for 50 customers with 2 endpoints each. Endpoints answer within 20 ms, which is included. 2 workers.

| | |
|---|---|
| half are faster than | 41 ms |
| 95% are faster than | 82 ms |
| 99% are faster than | 90 ms |

2027-01-01 20:31 UTC, commit e2e277f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 3 other containers running.

## Effect of broken endpoints on healthy ones

100 events a second for 30 seconds, for 50 customers with 2 endpoints each. In every second round, 10 customers' endpoints are broken: half answer 500 and half never answer. Only the 40 healthy customers are measured. 2 workers. Each number is the median of 3 rounds, with the lowest and highest in brackets, because one short stall of a shared computer can decide the slowest 1% of a round.

| | |
|---|---|
| All endpoints healthy: half are faster than | 47 ms (45 to 48) |
| All endpoints healthy: 95% are faster than | 88 ms (85 to 90) |
| All endpoints healthy: 99% are faster than | 96 ms (93 to 98) |
| 20% of endpoints broken: half are faster than | 42 ms (41 to 46) |
| 20% of endpoints broken: 95% are faster than | 82 ms (81 to 94) |
| 20% of endpoints broken: 99% are faster than | 91 ms (89 to 236) |

2027-01-01 20:32 UTC, commit e2e277f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 3 other containers running.

## Autoscaling speed

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each.

| | |
|---|---|
| Burst to 6 workers ready | 11 s |
| Burst to 7 workers ready | 26 s |
| Burst to 8 workers ready | 26 s |
| Last delivery to 1 worker | 51 s |

2027-01-01 20:35 UTC, commit e2e277f. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 3 other containers running.
