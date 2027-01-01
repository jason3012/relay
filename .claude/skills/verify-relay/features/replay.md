# Replay

Failed deliveries are kept, and a customer's endpoint can receive them again.

## Sub-features
- Replay one delivery, or all that failed in a time range.
- Replay is refused while the endpoint is disabled.

## How to get to it (user POV)
`GET …/endpoints/{endpoint}/failed`, then `POST …/endpoints/{endpoint}/replay` or `POST …/deliveries/{delivery}/replay`.

## Driving it with check.sh
`check.sh drive` breaks an endpoint, sends an event, and disables the endpoint, which moves its delivery to the failed list. It checks that replay is refused, then repairs, enables and replays. Proof: the event's delivery becomes `succeeded`.

## Gotchas
- Enabling sends nothing by itself. Only replay does.
