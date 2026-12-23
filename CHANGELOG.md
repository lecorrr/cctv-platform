# Changelog

## 0.6.2, 2026-12-23

What the first run on k3s itself has shown.

- Fixed: `install.sh --from-backup` stopped with "image not found" on a new server. Kubernetes answers before it has
  loaded the images, and the script now waits for the one that it needs at once.
- Fixed: while PostgreSQL was away, the API said so at once in Docker Compose, but only after up to two minutes in
  Kubernetes, which refuses connections to a service without a pod only now and then. Every connection to PostgreSQL now
  has five seconds, as those to the other databases had before. `cctv status` took a minute, and takes five seconds too.
- Fixed: `mediamtx`, `uplink` and `toolbox` may reach cameras at any address, and so their packets to a service without a
  pod left the server. A cluster with other addresses than k3s needs the new value `serviceNetwork`.
- Fixed: the page said that there is no recording of a vehicle that passed in the first ten seconds after a camera came
  back. It now plays the part of the recording that shows the vehicle.
- Fixed: a video stood still on its last picture when the camera had dropped out before the vehicle came.
- The drills fail when the right answer takes longer than a minute.

## 0.6.1, 2026-12-23

- Fixed: the platform did not start on a machine whose other projects had used up the addresses that Docker gives to
  networks by itself, which is after about thirty of them. Its networks now bring their own, from the range that is
  reserved for tests. `SUBNET` in `.env` changes them.
- The first start after this update stops everything once, to exchange the networks. The data stays.
- A proxy in front of the APIs that is named in `TRUSTED_PROXIES` as Docker's network now comes from `198.18.71.64/26`.

## 0.6.0, 2026-12-23

A page for operators.

- The address of the operators' API now shows a page, in Ukrainian and English: live alerts with their video, taking
  and closing them, searches with the recordings, the watchlist and the cameras. Everybody sees what their role allows.
- It is written in TypeScript with types from the contract, and loads nothing from anywhere else.
- `make page` says where it is, and `make test-browser` uses it in Chrome.

## 0.5.0, 2026-12-23

Installation on a server without internet, and what keeps it going there.

- `make bundle` builds one signed file with Kubernetes (k3s), every image, a Helm chart and the scripts. `install.sh`
  in it installs the platform, also in the place of a server that was lost, and the command `cctv` is there for the
  administrator. `cctv update` trusts only the vendor of the installed version, and `cctv rollback` goes back.
- Prometheus is part of every installation, with 19 alarms that say what to do first. `make status` shows them, and
  `make monitoring` starts a dashboard.
- `make support` packs metrics, logs and the state of the databases into one file for the vendor, without a plate, a
  login or a password in it. `make support-view` opens it at the vendor's.
- `make backup` makes an encrypted backup of everything that the platform cannot get back by itself, `make restore` puts
  one back, and `make backup-drill` loses the demo and compares.
- Fixed, in all versions before: after a restart of the API, or as soon as new records had made up for the missing ones,
  the platform took an audit log whose end had been cut off for a whole one.
- PostgreSQL and ClickHouse wrote plates into their logs when a statement failed or was slow. They no longer do.
- A service reports ready only when the database has the tables of its version, so the order of a start does not matter.
- A manual for the administrator of a site, `docs/operating.md`, and three decision records.

## 0.4.0, 2026-12-23

Exchange between independent sites and a centre.

- An installation can be the centre of others. The sites open one connection to it, over TLS on which both
  sides show certificates of the centre's own authority. `cctvctl centre`, `site` and `uplink` make, join and
  show it.
- A plate with the scope `shared` is looked for at every site, and its alerts come to the centre in their newest
  state. The line may be down for days: nothing is lost, and nothing comes twice.
- A search can go to all sites at once. Each of them writes it into its own audit log and may refuse, and the
  answer names those that were silent.
- The centre remembers the newest record of each site's audit log and notices when the log was rewritten.
  Either side can be restored from a backup and the two find together again.
- Two new services, `centre` and `uplink`, which do nothing at an installation that stands alone.
- `make centre` starts a centre for the demo on the same machine, and `make centre-drill` cuts the line.
- A licence needs the new feature `exchange` for a centre and for each of its sites.
- Contract of the operator API 1.3: `scope` in the watchlist, three new operations, the event `site-alert`.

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
