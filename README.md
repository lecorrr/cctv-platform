# cctv-platform

The backend of an on-premise video surveillance and vehicle search platform, for a site that
runs on its own servers and may have no internet. Cameras and analytics servers report the
vehicles they see. Operators get an alert within a fraction of a second when a watched plate
passes. Analysts search millions of detections by camera, time, plate, colour and appearance,
also when the plate was misread or was not read at all. Auditors see who searched for what,
and why.

It is written in Go around NATS JetStream, with PostgreSQL, ClickHouse and Qdrant. The point is
what happens on a bad day: services are killed in the middle of a batch, the event stream
restarts, a device sends everything twice, somebody edits the audit log. The tests do all of
that and then count.

Version 0.1.0 is the event side: reports, alerts, search, access and audit. Cameras and video,
licensing, exchange between sites and the offline installation are on the roadmap.

**All data here is made up.** A simulator invents the vehicles, the plates and the reader's
mistakes. The platform recognises vehicles and has no faces and no owners of plates, on purpose:
[ADR 8](docs/adr/0008-no-face-recognition.md).

## Quick start

With Docker and its Compose plugin:

```bash
make demo
```

The first run downloads the databases and builds the image, then a simulator reports 20 vehicles
a second from 12 cameras. The API listens on `127.0.0.1:8480`, the device API on
`127.0.0.1:8481`.

```bash
make alerts
```

```
17:28:31  new          normal AT4170MX  Ring road 2            x1  read as AT4I70MX
17:28:36  new          high   BH0707KP  Ring road 1            x1  read as BHO707KP
17:28:37  new          normal AT4170MX  Ring road 1            x1
```

The first two were misread, `1` as `I` and `0` as `O`, and matched anyway.

```bash
make search PLATE='*77*' MATCH=pattern
```

```bash
LOGIN=iryna make audit
```

olena is a supervisor and may do everything but read the audit log. andrii is an operator who
sees the Bridge cameras only and may not search. iryna is the auditor.

```bash
make drill
```

This one takes about two minutes. It stops ClickHouse, Qdrant, PostgreSQL and NATS one after the
other, checks what still works each time, and then kills everything at once. At the end it counts:

```
The traffic stops
  every detection arrived in ClickHouse and in Qdrant, and none became a dead letter ... ok
10335 detections in the stream since 2026-12-22 16:05:52
10335 in ClickHouse, 0 wait
10335 vectors in Qdrant, 0 wait
0 wait for the watchlist
0 dead letters
```

`make help` lists the rest, `make down` stops the stack and `make destroy` also deletes its data.

## What runs

| Part | Its job |
|---|---|
| `ingest` | takes reports from devices, checks each detection, stores it in the stream before it answers |
| `alerter` | matches plates against the watchlist, look-alikes too, and raises alerts |
| `indexer` | writes detections to ClickHouse and appearance vectors to Qdrant |
| `api` | the operators' API: alerts with a live stream, searches, watchlist, audit log |
| NATS JetStream | the events, kept for 72 hours; one user per service with the rights it needs |
| PostgreSQL | users, cameras, watchlist, alerts, audit log; one role per service |
| ClickHouse | detections for 92 days |
| Qdrant | what the vehicles looked like, as vectors |
| `cctvctl` | the administrator's command: setup, status, users, devices, audit check, dead letters |
| `opcli`, `camsim` | a terminal client for operators, and the traffic simulator |

[ARCHITECTURE.md](ARCHITECTURE.md) has the data flow, what happens when a part fails, and the
threat model. The decisions are written down one by one:

1. [Four services around one event stream](docs/adr/0001-services-and-boundaries.md)
2. [At-least-once delivery, and work that can be repeated](docs/adr/0002-delivery-and-idempotency.md)
3. [Detections sorted by camera, plates in tables of their own](docs/adr/0003-detections-in-clickhouse.md)
4. [Misread plates are found by distance over the distinct plates](docs/adr/0004-plate-search.md)
5. [The same vehicle without a plate: vectors in Qdrant](docs/adr/0005-appearance-search.md)
6. [Server-side sessions, four roles, camera groups](docs/adr/0006-sessions-roles-and-camera-groups.md)
7. [The audit log is a chain, and its end is kept elsewhere](docs/adr/0007-audit-log.md)
8. [Vehicles only, no faces](docs/adr/0008-no-face-recognition.md)

## How well it finds things

Measured on 10 million made-up detections of a million vehicles. The simulated reader gets one
character wrong in every thirteenth plate. 200 vehicles were searched by their true plates:

| Plate search | sightings found | plates of other vehicles per search |
|---|---:|---:|
| exact | 92.6% | 0.0 |
| similar, 1 character | 100.0% | 2.2 |
| similar, 2 characters | 100.0% | 74.8 |

`make bench` repeats this on your machine and adds the response times. It takes some minutes and
about 2 GB of disk space, and it uses databases of its own.

## Operating it

Administration happens on the server, with `docker compose run --rm ctl`:

```bash
docker compose run --rm ctl device add -name 'gate server' -camera 'Gate 1=North' -camera 'Gate 2=North'
```

It prints the key of the device and the ids of its cameras. The next one asks for a password:

```bash
docker compose run --rm ctl user add -login petro -role analyst -groups North
```

- **Passwords** are in `.env`, made by the first `make`. The databases accept no others, so the file
  belongs to every backup and moves along to a new folder.
- **Update:** `make up` builds the new version, runs the migrations and waits until every service
  is ready. The installed version is `VERSION` in `.env`.
- **Roll back:** put the previous version into `.env`, then `docker compose up --detach --wait`.
- **Metrics** for Prometheus are on port 9090 of every service, inside the Compose network. Worth
  an alarm: `consumer_lost_messages_total`, `consumer_messages_total{result="dead_letter"}`,
  a growing `consumer_pending_messages`, and `alert_delay_seconds`.
- **State:** `make status` compares the stream with the two search databases and shows what waits.
- **Dead letters** are messages that cannot be processed. `ctl dead-letters list` shows them with
  the reason, `ctl dead-letters replay` sends them through again after the fix.
- **A lost search database** is filled again from the stream: `ctl setup`, then
  `ctl reindex events` for ClickHouse or `ctl reindex vectors` for Qdrant. That covers the last 72
  hours; older data needs a backup.

## Checks

`make check` runs what needs no database: golangci-lint, the contract linters and the unit tests
with the race detector. `make test-integration` starts PostgreSQL, ClickHouse and Qdrant in
containers and runs everything. `make smoke` and `make drill` check a running demo from the
outside. CI runs all of them, compares the generated code with the contracts and looks for known
vulnerabilities.

The end-to-end test reports 4000 detections to the built programs, repeats some reports, kills
the indexer and the alerter with SIGKILL and restarts NATS. Then it accounts for every detection,
every vector and every sighting: none missing, none twice.

Working on the code needs Go 1.27 and Node.js, which runs the contract tools.

## Layout

```
api/              the contracts: OpenAPI for the two HTTP APIs, protobuf for the events
cmd/              one folder per program
deploy/           NATS and database configuration; the scripts for secrets, demo, smoke test and drill
docs/adr/         the decisions
internal/         access, alert, audit, detection, plate, search, watchlist: the rules, no I/O
                  bus, clickhouse, postgres, qdrant: one adapter per system
                  ingest, alerter, relay, operator, service: the services
test/             end-to-end test, benchmark, databases for the tests
```

## Known limits

- No TLS between the services and none on the two APIs. They listen on loopback, and a reverse
  proxy has to add TLS and limit sign-in attempts. Internal mutual TLS comes with 0.4.
- One server, one instance of every database. Losing the disk means restoring a backup, and the
  backup is not automated yet.
- Users and devices are managed on the command line only. No second factor, no directory.
- Alerts and audit records are kept for good. How long they may be kept is for the site's rules.
- The appearance vectors are simulated. A real recognition model plugs in at the device API.

## Roadmap

- 0.2: cameras and video: ONVIF discovery, RTSP through MediaMTX, recording, and the video around
  an alert
- 0.3: licensing without internet: signed licence files, features and limits per site
- 0.4: exchange between independent sites and a centre over NATS leaf nodes, with a link that may
  be down for days; mutual TLS
- 0.5: installation without internet: k3s, Helm, Argo CD, one bundle with every image, monitoring
