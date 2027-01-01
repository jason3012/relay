# Wiki log

## [2026-12-31] ingest | Kickoff interview, glossary and ADR 0001

## [2026-12-31] ingest | ADR 0002, and lessons from the milestone 1 to 4 reviews

## [2027-01-01] ingest | Core finished: results, README, and lessons from measuring

## [2027-01-01] lint | Overview now says where to find things and that the core is built

## [2027-01-01] decision | Master review of the core: change, then close

- The code meets the brief. The demo left unsafe settings behind, a "measured" claim had no measurement, and a bad isolation result was left out. All are corrected.
- Next come many slow endpoints, then two regions, fixed addresses, the portal and transformations. The portal is not first, because it would let customers add endpoints before many slow ones are handled.
- Two regions will be one active and one standby. Two active ones would weaken both promises.
