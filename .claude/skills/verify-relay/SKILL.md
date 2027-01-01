---
name: verify-relay
description: Drives the real Relay on its local Kubernetes cluster and proves that events are delivered, signed, isolated, replayed and not lost. Use after changing how Relay behaves, before calling such a change done, or when asked whether Relay works.
---

# Verify Relay

Relay is an HTTP API with background workers. `make test` checks the code. This checks the built image on the cluster.

Only one run at a time: every scenario empties the cluster's database. Don't start one while another, or a measurement, is running. Tests (`make test`) use separate containers and don't conflict.

## Launch

```sh
make up
```

It builds the image, creates the kind cluster `relay` if needed, and returns when every pod is ready. The first run takes a few minutes. Running it again installs your changes and restores the chart's settings, such as real-time waits.

## Doctor

```sh
.claude/skills/verify-relay/check.sh doctor
```

It changes nothing. It checks that the pods are ready, that they run the newest image, and that the API accepts the key. If the image is old, run `make up`.

## Drive

```sh
.claude/skills/verify-relay/check.sh drive
```

It takes under a minute, and covers [delivery](features/delivery.md), [replay](features/replay.md) and [URL safety](features/url-safety.md). It ends with `PASS`, or stops at the first failure.

For crashes, pausing and retries, run the demo, which takes about three minutes:

```sh
go run ./cmd/relaydemo run demo
```

It fails unless every delivery is accounted for. It rewrites `docs/results.*`, so run `git checkout docs/results.json docs/results.md` afterwards, unless you mean to publish new numbers.

## Evidence

- `drive` saves every response in `.kube/evidence/<time>/`. It is outside git and survives `make down`.
- The demo endpoints, not Relay, count what arrived. Trust that count over Relay's own records.
- The dashboard at http://localhost:13000 shows the run over time.

## Clean up

`make down` deletes the cluster. It leaves other kind clusters and your usual kubectl settings alone. `docker compose down` stops what the tests use.

## Features

[features/README.md](features/README.md) lists what users can do, and how to prove each.
