# Changelog

## 0.1.0, 2026-12-22

The event side of the platform.

- Reports from cameras and analytics servers over HTTP, stored in NATS JetStream before they are
  confirmed. Repeated reports count once.
- Alerts for watched plates, also for misread ones, with a live stream that continues after a lost
  connection.
- Search by camera, time, class, colour and plate (exact, with wildcards, or with one or two wrong
  characters) in ClickHouse, and by appearance in Qdrant.
- Four roles, camera groups, server-side sessions, device keys that can be revoked and replaced.
- An audit log that shows when it was changed, shortened or bypassed.
- Dead letters with replay, detection of messages lost unread, rebuilding a search database from
  the stream.
- Docker Compose stack, traffic simulator, terminal client, benchmark, eight architecture decision
  records.
- An end-to-end test that kills services and restarts NATS, and a drill that takes the databases of
  a running stack away one by one. Both count every detection afterwards.
