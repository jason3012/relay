# Delivery

An application sends an event once, and each matching endpoint receives it, signed.

## Sub-features
- The same key twice gives the same event, and one delivery.
- Each request carries a valid Standard Webhooks signature.
- An event shows its deliveries and every attempt.

## How to get to it (user POV)
`POST /v1/customers/{id}/events`, then `GET /v1/customers/{id}/events/{event}`.

## Driving it with check.sh
`check.sh drive` sends 20 events through the demo's endpoints, and then one event twice by hand. Proof: 40 distinct deliveries with no bad signatures, and the repeat returns the same event ID with status 200.

## Gotchas
- The demo's endpoints have private addresses, so the chart needs `allowPrivateAddresses`. The script sets it, and puts the normal settings back at the end.
