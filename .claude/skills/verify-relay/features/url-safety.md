# URL safety

A customer can't make Relay call private or internal addresses.

## Sub-features
- Creating an endpoint with a private address is refused.
- The address is checked again on every connection.

## How to get to it (user POV)
`POST /v1/customers/{id}/endpoints`.

## Driving it with check.sh
`check.sh drive` tries loopback, cloud metadata and private addresses. Proof: each is refused with status 400.

## Gotchas
- The script allows only the cluster's service range, `10.96.0.0/12`. Other private ranges stay blocked, and those are what it tries.
- Names that change address between the check and the connection are covered by `make test`, not here.
