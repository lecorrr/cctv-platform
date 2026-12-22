# 1. Four services around one event stream

Date: 2026-12-22. Status: accepted. Since 0.2 a fifth service, `recorder`, looks after the video:
[ADR 9](0009-recording-server.md).

## Context

Cameras report around the clock, operators search and handle alerts, and a site has nobody who
can repair a server at night. The parts fail differently and grow differently: writing to the
search index stops when ClickHouse is restarted, a watched vehicle must raise an alert all the
same, and a report must never wait for either. One team builds all of it.

## Decision

- Four services: `ingest` takes reports, `indexer` fills ClickHouse and Qdrant, `alerter`
  matches plates against the watchlist, `api` serves people. Each is stateless and can be
  restarted at any moment.
- They share one repository, one image and one set of rules (`internal/plate`, `watchlist`,
  `access`, `audit`), and nothing else. A report travels as an event on NATS JetStream. No
  service calls another.
- Each store has one job. PostgreSQL holds what must not contradict itself: users, cameras, the
  watchlist, alerts, the audit log. ClickHouse holds the detections, Qdrant their appearance
  vectors. Both can be filled again from the stream (`cctvctl reindex`), as far back as it
  reaches.
- The contracts come first: OpenAPI for the two HTTP APIs, protobuf for the events. The Go code
  for them is generated. CI refuses a change to the events that a service of the previous
  version could not read.

## Consequences

- With ClickHouse, Qdrant or PostgreSQL away, reports are still accepted: a running ingest needs
  NATS and its copy of the device list. Alerts keep working without the search databases.
- A new detection becomes searchable about a second later, not at once.
- Two services write to PostgreSQL: the alerter raises alerts, the api changes them. The state
  of an alert therefore changes only through conditional updates in the database.
- One image for all services is larger than it could be. In return a site without internet gets
  one file, and the versions of the services cannot drift apart.
