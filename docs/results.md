# Measured results

Written by `make demo` and `make measure`. Don't edit it by hand. The raw numbers are in `results.json`.

The customers' endpoints do the counting, not Relay. All of it, including the senders and the endpoints, shares one computer, so these numbers describe this setup and not Relay's limit on real servers.

## Crashes and broken endpoints

20,000 events for 50 customers with 2 endpoints each, sent over 40 seconds so that every crash happens while events arrive. Waits run 7,200 times faster, so 5 days last 60 seconds. 2 to 4 workers.

| | |
|---|---|
| Events sent and confirmed | 20,000 |
| Submissions repeated during crashes | 344 |
| Deliveries expected | 40,000 |
| Delivered | 37,600 |
| Failed and kept for replay | 2,400 |
| Received more than once | 49 |
| **Lost** | **0** |

What happened:

- 0 s: 4 endpoints go down for good
- 0 s: 2 endpoints stop answering for good
- 0 s: the burst begins
- 4 s: 14 more endpoints go down
- 6 s: kill relay worker (2 processes)
- 9 s: kill relay scheduler (1 processes)
- 12 s: kill elasticmq (1 processes)
- 16 s: kill postgres (50 processes)
- 24 s: kill relay api (2 processes)
- 30 s: kill relay worker (2 processes)
- 35 s: the 14 endpoints come back
- 117 s: every delivery is accounted for

2027-01-01 20:13 UTC, commit 187c736. Apple M1 Pro, Docker with 8 CPUs and 8319770624 bytes of memory, 3 unrelated containers running.

## Deliveries per second

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 20 ms. 4 workers.

| | |
|---|---|
| Deliveries per second, median | 3,165 |
| Deliveries made | 80,000 |

2027-01-01 20:15 UTC, commit 187c736. Apple M1 Pro, Docker with 8 CPUs and 8319770624 bytes of memory, 3 unrelated containers running.

## Delivery latency

100 events a second for 40 seconds, for 50 customers with 2 endpoints each. Endpoints answer within 20 ms, which is included. 2 workers.

| | |
|---|---|
| half are faster than | 65 ms |
| 95% are faster than | 110 ms |
| 99% are faster than | 118 ms |

2027-01-01 20:16 UTC, commit 187c736. Apple M1 Pro, Docker with 8 CPUs and 8319770624 bytes of memory, 3 unrelated containers running.

## Effect of broken endpoints on healthy ones

100 events a second for 30 seconds, for 50 customers with 2 endpoints each, twice. The second time, 10 customers' endpoints are broken: half answer 500 and half never answer. Only the 40 healthy customers are measured. 2 workers.

| | |
|---|---|
| All endpoints healthy: half are faster than | 60 ms |
| All endpoints healthy: 95% are faster than | 109 ms |
| All endpoints healthy: 99% are faster than | 176 ms |
| 20% of endpoints broken: half are faster than | 69 ms |
| 20% of endpoints broken: 95% are faster than | 139 ms |
| 20% of endpoints broken: 99% are faster than | 1036 ms |

2027-01-01 20:17 UTC, commit 187c736. Apple M1 Pro, Docker with 8 CPUs and 8319770624 bytes of memory, 3 unrelated containers running.

## Autoscaling speed

40,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each.

| | |
|---|---|
| Burst to 2 workers ready | 16 s |
| Burst to 6 workers ready | 16 s |
| Burst to 8 workers ready | 32 s |
| Last delivery to 1 worker | 49 s |

2027-01-01 20:18 UTC, commit 187c736. Apple M1 Pro, Docker with 8 CPUs and 8319770624 bytes of memory, 3 unrelated containers running.
