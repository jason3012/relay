# Relay

Relay is a webhook delivery service. An application sends it an event once, such as "invoice paid". Relay delivers it to each of that customer's endpoints, and keeps trying until it succeeds or gives up.

It makes two promises:

1. **An accepted event is never lost**, even if any part of Relay crashes at any moment.
2. **A broken endpoint never slows down the healthy ones.**

Everything runs on one computer, at no cost. [Measured results](docs/results.md) shows how well it keeps those promises.

## Try it

You need Docker, [kind](https://kind.sigs.k8s.io), kubectl, Helm and Go 1.25.

```sh
make demo
```

This builds Relay, starts it on a local Kubernetes cluster (the first time takes a few minutes), and sends 20,000 events over 40 seconds. Meanwhile it breaks endpoints and kills workers, the scheduler, the queue, the API and Postgres. At the end it accounts for every delivery. The dashboard is at http://localhost:13000 while it runs.

| Command | What it does |
|---|---|
| `make up` | Start Relay without the demo |
| `make demo` | Start Relay, run the demo, and update its part of `docs/results.md` |
| `make measure` | Run the demo and every measurement, and write `docs/results.md` |
| `make test` | Run the tests, which start Postgres and the SQS emulator in Docker |
| `make down` | Delete the local cluster |

## How it works

```mermaid
flowchart LR
    app[Application] -->|event| api[Intake API]
    api -->|"event and its deliveries,<br>in one transaction"| pg[(Postgres<br>the record)]
    scheduler[Scheduler] <-->|find due deliveries| pg
    scheduler -->|"this one is ready"| sqs[[SQS]]
    sqs --> workers[Workers]
    workers <-->|claim, then record| pg
    workers -->|signed request| endpoints[Customers' endpoints]
    keda[KEDA] -.->|queue length| sqs
    keda -.->|adds and removes| workers
```

1. The **API** saves an event and one delivery per matching endpoint, then confirms. If the application gets no answer, it can safely send the same key again.
2. The **scheduler** finds deliveries that are due and puts a message for each on SQS.
3. A **worker** claims the delivery, saves that it is starting an attempt, sends the request, and records the result.
4. If a worker dies, its claim runs out after 30 seconds and the scheduler queues the delivery again.

## Key decisions

**Postgres is the record, and SQS only says what is ready.** SQS can't delay a message for more than 15 minutes, and retries wait up to 10 hours. Keeping all the waiting in Postgres means there is one retry system instead of two, and losing the whole queue loses nothing. The cost is several database writes per delivery. [ADR 0001](docs/adr/0001-postgres-is-the-record-sqs-only-signals.md) has the details.

**Deliveries can repeat, but not disappear.** If a worker dies after an endpoint answers but before recording it, Relay can't know whether the event arrived. It sends it again with the same message ID, so the endpoint can ignore the repeat. A test kills a worker at exactly that moment.

**Limits apply before the queue.** Each endpoint may have only 10 deliveries queued or in progress. If a slow endpoint could fill the queue, every other endpoint would wait behind it.

**Slow endpoints share one limit.** An endpoint that answers after seconds never fails, so it is never paused. Enough of them could hold every request the workers can have in progress. After one answer that takes a second, an endpoint counts as slow, and all slow endpoints together get only part of the workers. A request that runs for a second also moves to a separate set of slots, because nobody knows in advance that it will be slow. [ADR 0003](docs/adr/0003-slow-endpoints-share-one-cap.md) has the details.

**Pausing protects both sides.** After 10 failures in a row an endpoint is paused, and its deliveries use up no attempts. Relay then tests it with one real delivery at a time. All of these rules are one function with no database or clock, in [`internal/health`](internal/health/health.go).

**Addresses are checked while connecting.** Customers choose the URLs, so Relay must not be tricked into calling its own network. Checking the URL is not enough, because a name can point somewhere else a moment later. Relay checks the address it is about to connect to.

**Autoscaling can only see the queue.** The backlog waits in Postgres, so the queue's cap has to be larger than the length that asks for the most workers. The Helm chart refuses settings that break this.

## Using the API

```sh
auth='Authorization: Bearer local-development-key'
api=http://localhost:18080/v1

curl -X PUT  -H "$auth" $api/customers/acme -d '{"name": "Acme"}'
curl -X POST -H "$auth" $api/customers/acme/endpoints \
  -d '{"url": "https://example.com/webhooks", "event_types": ["invoice.paid"]}'
curl -X POST -H "$auth" $api/customers/acme/events \
  -d '{"key": "invoice-42-paid", "type": "invoice.paid", "data": {"invoice": 42}}'
```

Creating an endpoint returns its signing secret, once. Requests are signed as [Standard Webhooks](https://www.standardwebhooks.com) describes, so its libraries can verify them.

| Request | What it does |
|---|---|
| `GET /customers/{id}/endpoints` | List endpoints and whether they are paused or disabled |
| `GET /customers/{id}/events/{event}` | Show an event, its deliveries and every attempt |
| `POST /customers/{id}/endpoints/{endpoint}/disable` or `/enable` | Stop or restart sending |
| `GET /customers/{id}/endpoints/{endpoint}/failed` | List failed deliveries |
| `POST /customers/{id}/deliveries/{delivery}/replay` | Replay one failed delivery |
| `POST /customers/{id}/endpoints/{endpoint}/replay` | Replay those that failed in a time range |

## Known limits

- Deliveries can arrive more than once and out of order.
- There is one Postgres, on one disk, with no copy. Crashes lose nothing, but losing that disk loses everything on it.
- One endpoint gets at most `endpointLimit` deliveries (10) each time the scheduler looks, which is every 100 ms. An endpoint that should get more than about 100 a second falls behind, however fast it answers.
- Replaying a very large time range is one database change. If it takes longer than the API's 10 seconds, nothing is replayed, and the range has to be split.
- Nothing is deleted automatically. An abandoned endpoint keeps adding to the failed list.
- Signing secrets are stored unencrypted, because Relay needs them to sign.
- The scheduler looks at every endpoint each round, which suits thousands of endpoints, not millions.
- A sudden burst to slow endpoints that Relay has never seen can still delay healthy deliveries for a moment. Relay needs a second to notice a slow answer. In the measured burst to 100 such endpoints, 1% of healthy deliveries took longer than 1.2 seconds. If more slow requests start in that time than a worker has long slots for (200), healthy deliveries wait until some of them end, which takes up to 15 seconds.
- One answer that takes a second is enough to be treated as slow, until 10 quick answers in a row. An endpoint that always answers just under a second counts as quick.
- All slow endpoints together have at most `slowLimit` requests in progress (100 by default). With answers after 5 seconds, that is about 20 deliveries a second for all of them, and the rest wait in Postgres. Autoscaling doesn't react to that backlog. Raising `worker.minReplicas` raises the limit.
- An endpoint that never answers also counts as slow. It shares that limit, so it can take longer to reach the 10 failures that pause it.

## Documents

The [brief](docs/brief.md) has the full requirements, and the [glossary](GLOSSARY.md) defines the words used here.
