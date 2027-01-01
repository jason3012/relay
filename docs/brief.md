# Relay: project brief

## What it is
Relay is a webhook delivery service. An application sends Relay an event once (for example, "invoice paid"), and Relay delivers it to each of that customer's subscribed endpoints, retrying until it succeeds or gives up.

Terms used here are defined in the [glossary](../GLOSSARY.md).

**The main goal:** never lose an accepted event, and never let one broken endpoint slow down the healthy ones.

## What to build
- **Intake API:** accepts events, ignores duplicate submissions, and saves each event before confirming it.
- **Delivery workers:** send events to endpoints over HTTP and record every attempt.
- **Signing:** sign every request following the Standard Webhooks spec, with a message ID that stays the same across retries.
- **Retries:** 8 attempts in total: immediately, then after 5s, 5m, 30m, 2h, 5h, 10h and 10h, with some random variation. Respect "retry later" responses (see "Retry later responses"). While an endpoint is paused, its deliveries use up no attempts.
- **Isolation:** limit how much any single endpoint can consume, and pause endpoints that keep failing (see "Pausing endpoints").
- **Failed deliveries and replay:** keep deliveries that used up their attempts, or whose endpoint was disabled, and allow them to be resent. A replay keeps the same message ID and gets a fresh set of 8 attempts. The endpoint must be enabled.
- **URL safety:** customers supply the URLs, so block requests to internal or private network addresses.
- **Monitoring:** a dashboard showing throughput, latency, retries, failures and worker count.

## Events and customers
- **One application:** each Relay install serves one sending application, which uses a secret API key to send events and manage customers.
- **One customer per event:** every event names one customer. Relay sends it only to that customer's endpoints that subscribe to its event type. An endpoint subscribes to chosen types or to all of them.
- **Deliveries are created when the event arrives,** in the same transaction that saves it. Endpoints added later do not receive earlier events.
- **No matching endpoints:** the event is still saved and confirmed, with no deliveries.
- **Duplicates:** the application sends its own unique key with each event. A database uniqueness rule on customer and key enforces this, so two simultaneous submissions cannot both be saved.
  - Same key and same contents: Relay returns the original event and sends nothing new.
  - Same key and different contents: Relay rejects the request.
  - Keys are kept for as long as the event is.

## Pausing endpoints
- **When:** after 10 failures in a row, the endpoint is paused for 1 minute. "Retry later" responses are respected and do not count toward the 10.
- **While paused:** its deliveries wait in Postgres and use up no attempts.
- **Testing:** when the pause ends, Relay sends one real delivery as a test.
  - If it succeeds, the endpoint resumes gradually, so the backlog does not knock it over again. Only the test ends a pause. Requests that were already in progress do not.
  - If it fails, the test is recorded but does not count toward that delivery's 8 attempts. The next pause is longer, up to 1 hour.
- **Disabling:** an endpoint with no success for 5 days is disabled, measured from its first failure since its last success. It must also have had at least 10 unsuccessful responses in that time, so a quiet endpoint is not disabled after one or two. Its waiting deliveries move to the failed list, where they are kept and can be resent.

## Disabled endpoints
- **How it happens:** Relay disables an endpoint under the 5-day rule above, or a customer disables it on purpose, for example for maintenance. The same rules apply to both.
- **New events:** a matching disabled endpoint still gets a delivery, which goes straight to the failed list with the reason "endpoint disabled" and no attempts.
- **Enabling:** only a person can enable it again, through the API or later the portal. Its failure count and 5-day clock start fresh.
- **Nothing is resent automatically.** Someone replays one delivery, or all that failed in a time range. Replays follow the normal per-endpoint limits.
- **Known limit:** an abandoned endpoint keeps adding to the failed list. There is no automatic cleanup, and the README says so.

## Retry later responses
- **What counts:** a 429 or 503 response with a `Retry-After` time in the future, as seconds or a date. Without one, it is an ordinary failure.
- **Who waits:** the whole endpoint. Its other deliveries wait and use up no attempts.
- **How long:** as long as the endpoint asks, up to 10 hours. The delivery that got the response waits for its normal retry time if that is longer.
- **Attempts:** the response uses one attempt of the delivery that got it, unless that delivery was a pause test.
- **Disabling:** it counts as "not a success" for the 5-day limit, including the minimum of 10 unsuccessful responses. An endpoint that only ever says "retry later" is eventually disabled.

## Stack
- Go
- Postgres
- AWS SQS, run locally through a free emulator that needs no account
- Docker, with a local Kubernetes cluster (kind), Helm, and autoscaling on queue length (KEDA)
- Prometheus and Grafana
- GitHub Actions for tests and builds

## Boundaries
- Runs entirely on a laptop at no cost. No managed cloud Kubernetes.
- A 2xx response is the only success. Redirects and timeouts (15s) are failures.
- Delivery is "at least once": duplicates are acceptable, lost events are not.
- Crashing any component at any moment must not lose an accepted event.
- SQS can only delay a message by 15 minutes, so longer retry waits need another mechanism (see [ADR 0001](adr/0001-postgres-is-the-record-sqs-only-signals.md)).
- Tests and demos need a way to speed up the retry clock. Pause lengths and the 5-day limit follow the same clock.
- The URL safety block needs an explicit, off-by-default exception so local mock endpoints can be used in tests and demos.
- Original code. Do not fork or copy an existing webhook gateway.
- Built by one person alongside classes, about 10 to 12 hours a week. The core above comes first and should be working and measured before the expanded features.

## Expanded features (part of the project, built after the core)
- **Customer web portal:** customers log in, manage their endpoints, view delivery history and replay failed deliveries. Customers only see their own data.
- **Payload transformations:** customers can reshape an event before it is sent. Their code runs isolated, with time and memory limits and no network or file access.
- **Multi-region:** two local clusters stand in for two regions, and a demo shows that losing one does not lose accepted events. Describe it as simulated.
- **Fixed outbound IP addresses:** all deliveries can be routed through a proxy with a stable address, shown locally. No paid cloud networking.

## Done means
- A single command starts everything and runs a demo: many mock endpoints receive a burst of events, some endpoints go down, some workers are killed, and a final report shows what was sent, delivered, failed and duplicated.
- Measured results for: deliveries per second, delivery latency, events lost under crashes (target: zero), effect of broken endpoints on healthy ones, and autoscaling speed.
- All reported numbers come from scripts in the repo. Nothing is estimated or invented.
- A README with an architecture diagram and the key design decisions.

## Stretch goals (only after everything above works)
- A second signature type (Ed25519)
- In-order delivery per endpoint
- One test run against real AWS SQS within the free tier, compared with the emulator
