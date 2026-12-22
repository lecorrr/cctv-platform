# Changelog

## 0.3.0, 2026-12-23

Licences that work without internet.

- A licence is a signed file for one installation, with a number of cameras, features and a last day.
  `cctvctl licence` asks for one, installs it and shows how the installation stands; `licensor` is the
  vendor's side. `make licence` plays both.
- An installation without a licence has a trial of 30 days with up to 16 cameras. One from 0.2 starts it with
  this update.
- After the end of a licence there are 30 days of grace, and then the searches stop. Alerts, their videos,
  recording and the audit log never do.
- Contract of the operator API 1.2: `GET /v1/licence`.
- `cctvctl device restore` brings a revoked device back. `device new-key` did that too and now only changes
  the key.

## 0.2.0, 2026-12-23

Cameras and video.

- Cameras are found with ONVIF, or connected by their RTSP address, and recorded by MediaMTX. A new
  service, `recorder`, keeps its list of cameras in line with the database and says for each one
  whether it is recorded, since when, and why not.
- Every alert keeps the video around it, from ten seconds before the first sighting to twenty after
  it. The alert comes to the operators again when its video is there, or when there is none.
- The SHA-256 of every video is in the audit log. `cctvctl videos verify` finds files that were
  changed or removed.
- Analysts and supervisors can list and play the recordings of their cameras, with a reason.
- The demo has four cameras that draw their pictures themselves, with ONVIF, passwords and a wrong
  clock. `make cameras`, `make video` and `make discover` are new.
- The drill also takes the recording server and the cameras away.
- An update adds its new passwords to an existing `.env`, and the setup creates new database roles.
- Contract of the operator API 1.1: `video` in cameras and alerts, and three new operations.

## 0.1.2, 2026-12-22

- `make drill` and `make smoke` hung in a terminal: `timeout` moved Docker Compose to its background,
  where reading the keyboard stops a program. `opcli alerts` now has a time limit of its own.
- The drill shows which check it is waiting for.

## 0.1.1, 2026-12-22

- `make drill` failed with Docker Compose 2, which prints an empty line after a command that fails.
  It also starts everything again when a check fails.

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
