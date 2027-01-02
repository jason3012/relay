# Relay

Relay accepts events from one application and delivers them to the endpoints of that application's customers.

## Language

**Application**:
The system that sends events to Relay and manages its customers there. Each Relay install has one.
_Avoid_: Producer, sender, tenant

**Customer**:
Someone who receives webhooks from the application and owns endpoints.
_Avoid_: Tenant, account, user, consumer

**Endpoint**:
A customer's URL, with its own signing secret and the event types it subscribes to.
_Avoid_: Destination, subscription, target

**Event type**:
The name for a kind of event, such as `invoice.paid`, that endpoints subscribe to.
_Avoid_: Topic, channel

**Event**:
Something that happened to one customer, sent to Relay once.
_Avoid_: Message, notification

**Delivery**:
One event going to one endpoint. An event with three matching endpoints has three deliveries.
_Avoid_: Job, task, send

**Attempt**:
One HTTP request made for a delivery.
_Avoid_: Try, retry

**Failed delivery**:
A delivery Relay has stopped attempting, because its attempts ran out or its endpoint was disabled. It is kept and can be replayed.
_Avoid_: Failed event, dead letter

**Replay**:
Resending a failed delivery, with the same message ID and a fresh set of attempts.
_Avoid_: Redrive, resend

**Paused endpoint**:
An endpoint Relay has temporarily stopped sending to after repeated failures. It is still enabled, and its deliveries wait.
_Avoid_: Broken, open circuit

**Test delivery**:
The one real delivery sent when a pause ends, to find out whether the endpoint has recovered.
_Avoid_: Probe, health check

**Slow endpoint**:
An endpoint that recently took a second or more to answer. Slow endpoints share one limit, until each has answered quickly ten times in a row. A slow endpoint can also be paused.
_Avoid_: Throttled, degraded

**Disabled endpoint**:
An endpoint Relay has stopped sending to until someone enables it again.
_Avoid_: Paused, deleted
