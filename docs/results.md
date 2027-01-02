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
| No endpoint slow: half are faster than | 51 ms (49 to 56) |
| No endpoint slow: 95% are faster than | 77 ms (74 to 317) |
| No endpoint slow: 99% are faster than | 107 ms (85 to 439) |
| No endpoint slow: slowest delivery | 692 ms (129 to 5054) |
| No endpoint slow, first 5 seconds: half are faster than | 52 ms (51 to 72) |
| No endpoint slow, first 5 seconds: 95% are faster than | 78 ms (76 to 406) |
| No endpoint slow, first 5 seconds: 99% are faster than | 92 ms (87 to 465) |
| 26 endpoints slow: half are faster than | 2324 ms (2323 to 2337) |
| 26 endpoints slow: 95% are faster than | 4364 ms (4308 to 4422) |
| 26 endpoints slow: 99% are faster than | 4779 ms (4689 to 4807) |
| 26 endpoints slow: slowest delivery | 6249 ms (6228 to 6286) |
| 26 endpoints slow, first 5 seconds: half are faster than | 1351 ms (1327 to 1379) |
| 26 endpoints slow, first 5 seconds: 95% are faster than | 2652 ms (2643 to 2661) |
| 26 endpoints slow, first 5 seconds: 99% are faster than | 2689 ms (2687 to 2700) |
| 100 endpoints slow: half are faster than | 40707 ms (40669 to 40956) |
| 100 endpoints slow: 95% are faster than | 71614 ms (71135 to 71960) |
| 100 endpoints slow: 99% are faster than | 72493 ms (72005 to 72840) |
| 100 endpoints slow: slowest delivery | 72776 ms (72207 to 73044) |
| 100 endpoints slow, first 5 seconds: half are faster than | 13127 ms (13117 to 13251) |
| 100 endpoints slow, first 5 seconds: 95% are faster than | 17462 ms (17454 to 17519) |
| 100 endpoints slow, first 5 seconds: 99% are faster than | 17501 ms (17484 to 17648) |
| Burst to 100 slow endpoints: half are faster than | 11047 ms (10914 to 11321) |
| Burst to 100 slow endpoints: 95% are faster than | 23665 ms (22095 to 23763) |
| Burst to 100 slow endpoints: 99% are faster than | 24777 ms (23236 to 24839) |
| Burst to 100 slow endpoints: slowest delivery | 25023 ms (23444 to 25065) |
| Burst to 100 slow endpoints, first 5 seconds: half are faster than | 22727 ms (21311 to 22840) |
| Burst to 100 slow endpoints, first 5 seconds: 95% are faster than | 24827 ms (23265 to 24873) |
| Burst to 100 slow endpoints, first 5 seconds: 99% are faster than | 24993 ms (23416 to 25021) |

2027-01-02 00:45 UTC, commit 08cdaed. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.

## Autoscaling speed

80,000 events for 100 customers with 2 endpoints each, sent as fast as Relay accepts them. Endpoints answer within 500 ms. 1 to 8 workers, aiming for 50 queued messages each. Each number is the median of 3 rounds, with the lowest and highest in brackets.

| | |
|---|---|
| From the burst to 8 workers ready | 30 s (16 to 36) |
| From the last delivery to 1 worker | 57 s (45 to 69) |

2027-01-01 23:26 UTC, commit ec10f47. Apple M1 Pro, Docker with 8 CPUs and 8.3 GB of memory, 5 other containers running.
