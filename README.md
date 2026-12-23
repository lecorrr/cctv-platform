# cctv-platform

The backend of an on-premise video surveillance and vehicle search platform, for sites that
run on their own servers and may have no internet. Cameras and analytics servers report the
vehicles they see. Operators get an alert within a fraction of a second when a watched plate
passes, and half a minute later the video of that moment. Analysts search millions of detections
by camera, time, plate, colour and appearance, also when the plate was misread or was not read
at all, and play what the cameras recorded. Auditors see who searched and watched what, and why.
Several sites can have a centre, which looks for a plate at all of them.

It is written in Go around NATS JetStream, with PostgreSQL, ClickHouse and Qdrant, and MediaMTX
for the video. The point is what happens on a bad day: services are killed in the middle of a
batch, the event stream restarts, a camera drops out in the middle of an alert, a device sends
everything twice, the line between a site and its centre breaks, somebody edits the audit log or a
video. The tests do all of that and then count.

Version 0.4 has reports, alerts, search, video, access, audit, licensing and the exchange between
sites. The offline installation is on the roadmap.

**All data here is made up.** A simulator invents the vehicles, the plates and the reader's
mistakes, and draws the pictures of the cameras. The platform recognises vehicles and has no faces
and no owners of plates, on purpose: [ADR 8](docs/adr/0008-no-face-recognition.md).

## Quick start

With Docker and its Compose plugin:

```bash
make demo
```

The first run downloads the databases and builds the image, then a simulator reports 20 vehicles
a second from 12 cameras. Four of them have video: H.264 over RTSP, found and connected through
ONVIF, as real cameras are. The API listens on `127.0.0.1:8480`, the device API on `127.0.0.1:8481`.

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
make video
```

This saves the newest video of an alert to `alert.mp4`: the ten seconds before the vehicle was
seen and the twenty after it. The vehicle is in the middle of the picture at the moment that the
alert names. Here it is AB2272AI, 0.04 seconds after its alert:

![Four lanes of made-up vehicles with their plates, the yellow one with the plate AB2272AI in the middle](docs/alert-video.png)

```bash
make search PLATE='*77*' MATCH=pattern
```

```bash
LOGIN=iryna make audit
```

olena is a supervisor and may do everything but read the audit log. andrii is an operator who
sees the Bridge cameras only, and may neither search nor play recordings. iryna is the auditor.

```bash
make drill
```

This one takes about three minutes. It stops ClickHouse, Qdrant, PostgreSQL, NATS, the recording
server and the cameras one after the other, checks what still works each time, and then kills
everything at once. At the end it counts:

```
The traffic stops
  every detection arrived in ClickHouse and in Qdrant, and none became a dead letter ... ok
  the videos of the alerts are as they were stored ... ok
49315 detections in the stream since 2026-12-22 22:50:22
49315 in ClickHouse, 0 wait
49315 vectors in Qdrant, 0 wait
0 wait for the watchlist
0 dead letters
112 videos of alerts, 0 still to come, 3 without a recording
```

```bash
make centre
```

This starts a second installation on the same machine and makes it the centre of the first one. The two
know each other by their certificates and share nothing but one connection, which the site opens.
`make centre-alerts` shows what the site reports, and this one cuts the line, takes the centre away and
kills the site:

```bash
make centre-drill
```

```
The line is cut
  the site notices ... ok
  alerts still come at the site ... ok
  the centre says that it knows nothing of the site ... ok
KA0242TT is looked for, shared
  the site is in touch again ... ok
  it now looks for the plate that was added meanwhile ... ok
  alerts arrive at the centre again ... ok
```

`make help` lists the rest, `make down` stops everything and `make destroy` also deletes the data.

## What runs

| Part | Its job |
|---|---|
| `ingest` | takes reports from devices, checks each detection, stores it in the stream before it answers |
| `alerter` | matches plates against the watchlist, look-alikes too, and raises alerts |
| `indexer` | writes detections to ClickHouse and appearance vectors to Qdrant |
| `recorder` | tells MediaMTX which cameras to record, and keeps the video around every alert |
| `api` | the operators' API: alerts with a live stream and their video, searches, recordings, watchlist, audit log, sites |
| `uplink` | connects this site to its centre, and does nothing without one |
| `centre` | what the sites connect to when this installation is a centre, and opens no port otherwise |
| NATS JetStream | the events, kept for 72 hours; one user per service with the rights it needs |
| PostgreSQL | users, cameras, watchlist, alerts, audit log; one role per service |
| ClickHouse | detections for 92 days |
| Qdrant | what the vehicles looked like, as vectors |
| MediaMTX | the video of the cameras, recorded for a day |
| `cctvctl` | the administrator's command: setup, status, users, devices, cameras, the licence, the centre and its sites, checks of the audit log and the videos, dead letters |
| `opcli`, `camsim` | a terminal client for operators, and the simulator of traffic and cameras |
| `licensor` | the vendor's program, which signs licences and never goes to a site |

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
9. [A recording server that we steer and do not trust](docs/adr/0009-recording-server.md)
10. [The video of an alert is evidence](docs/adr/0010-video-of-an-alert.md)
11. [A licence is a signed file, and its end blinds nobody](docs/adr/0011-licences.md)
12. [Sites call their centre, and every record has one owner](docs/adr/0012-exchange-between-sites.md)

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

- **Passwords** are in `.env`, made by the first `make`. The databases accept no others, and neither the
  addresses of the cameras nor the keys between a site and its centre can be read without the secrets in
  it, so the file belongs to every backup and moves along to a new folder.
- **Update:** pull the new version, then `make up`. It builds the image, adds what is new to `.env`,
  runs the migrations and waits until every service is ready. The installed version is `VERSION`
  in `.env`.
- **Roll back:** check out the previous version, `git checkout v0.1.2`, then `make up`. The previous
  version works with the newer tables. After going back to 0.1, its containers know nothing of the
  video, and `docker compose up --detach --remove-orphans` stops what is left of it.
- **Metrics** for Prometheus are on port 9090 of every service, inside the Compose network. Worth
  an alarm: `consumer_lost_messages_total`, `consumer_messages_total{result="dead_letter"}`,
  a growing `consumer_pending_messages`, `alert_delay_seconds`, `cameras_recorded` below
  `cameras_with_video`, `alert_videos_total{state="missing"}`, `video_folder_free_bytes`,
  `licence_days_left`, `uplink_connected` below `uplink_joined`, `centre_site_online` and
  `centre_site_log_broken`.
- **State:** `make status` compares the stream with the two search databases and shows what waits.
- **Dead letters** are messages that cannot be processed. `ctl dead-letters list` shows them with
  the reason, `ctl dead-letters replay` sends them through again after the fix.
- **A lost search database** is filled again from the stream: `ctl setup`, then
  `ctl reindex events` for ClickHouse or `ctl reindex vectors` for Qdrant. That covers the last 72
  hours; older data needs a backup.
- **Videos:** `ctl videos verify` compares every video of an alert with its hash in the audit log.

### Connecting a camera

A camera is registered once with the device that reports its detections, as `Gate 1` above. This
finds the cameras in the networks of the machine:

```bash
make discover
```

```
http://192.0.2.10/onvif/device_service                       Gate (H1)
1 cameras answered
```

The next one asks for the camera's password and connects the stream with the largest picture;
`-profile` chooses another. A camera without ONVIF is given with `-rtsp rtsp://192.0.2.10:554/stream`
in place of `-onvif`.

```bash
docker compose run --rm ctl camera connect -camera 'Gate 1' -onvif 192.0.2.10 -user viewer
```

```bash
docker compose run --rm ctl camera list
```

The list says since when a camera is recorded, or why it is not. `RECORDINGS_MAX_AGE` in `.env` is
how long recordings are kept. A camera with 4 Mbit/s fills 43 GB a day, one of the demo's 0.9 GB.

### Licences

A new installation has a trial of 30 days with up to 16 cameras. After that it needs a licence, which is
a signed file: the site asks, the vendor signs, the site installs, and none of it needs a network.
`make licence` plays both sides on one machine. At a customer's it is three steps on two machines:

```bash
docker compose run --rm -T ctl licence request > request.json
```

```bash
licensor issue -customer 'Bridge' -cameras 50 -until 2027-12-31 -features video < request.json > licence.txt
```

```bash
docker compose run --rm -T ctl licence install < licence.txt
```

`ctl licence show` and `make status` say how it stands. When a licence ends, there are 30 days of
grace, and then the searches stop. Alerts, their videos, recording and the audit log go on.

### Several sites

One installation becomes the centre. The address is the one under which the sites reach it, better a name than a
number; `CENTRE_BIND` in `.env` opens the port 8483 to them, and the firewall should let in the sites alone.

```bash
docker compose run --rm ctl centre make -address centre.example:8483
```

A site joins with two files, which hold nothing secret. At the site:

```bash
docker compose run --rm -T ctl uplink request > request.pem
```

At the centre:

```bash
docker compose run --rm -T ctl site add -name Kyiv < request.pem > answer.json
```

At the site again:

```bash
docker compose run --rm -T ctl uplink join < answer.json
```

It prints the fingerprint of the centre, which has to be the one that `ctl centre show` prints there. From then
on a watch entry with the scope `shared` is looked for at every site, and its alerts come to `GET /v1/site-alerts`
and the live stream of the centre. Users of the centre see a site when they are in the camera group with its name.
`POST /v1/searches/sites` searches them, unless the site has said `ctl uplink searches off`.

`ctl uplink show` at the site and `ctl site list` at the centre say how the two are doing. The licences of both
need the feature `exchange`.

## Checks

`make check` runs what needs no database: golangci-lint, the contract linters and the unit tests
with the race detector. `make test-integration` starts PostgreSQL, ClickHouse, Qdrant and MediaMTX
in containers and runs everything. `make smoke` and `make drill` check a running demo from the
outside. CI runs all of them, compares the generated code with the contracts and looks for known
vulnerabilities.

The end-to-end tests run the built programs:

- One reports 4000 detections, repeats some reports, kills the indexer and the alerter with SIGKILL and
  restarts NATS. Then it accounts for every detection, every vector and every sighting: none missing,
  none twice.
- One kills the recorder between an alert and its video, and then compares the video with its hash and its
  times.
- One runs a centre and a site. While alerts flow, it cuts the line, kills the program on either side and
  restarts the NATS of the centre. In the end both have the same alerts in the same states.
- One follows a licence from the vendor to the site and tries to change it on the way.

The simulator draws the time into its pictures as a strip of black and white squares. `make smoke`
reads it back from the finished video, so a video that shows the wrong moment fails the check.

Working on the code needs Go 1.27 and Node.js, which runs the contract tools.

## Layout

```
api/              the contracts: OpenAPI for the two HTTP APIs, protobuf for the events and between the sites
cmd/              one folder per program
deploy/           configuration of NATS, MediaMTX and the databases; the scripts for secrets, demo, smoke test and drills
docs/adr/         the decisions
internal/         access, alert, audit, detection, exchange, licence, pki, plate, sealed, search, video, watchlist:
                  the rules, no I/O
                  bus, link, clickhouse, mediamtx, onvif, postgres, qdrant, videofiles: one adapter per system
                  ingest, alerter, recorder, relay, centre, uplink, operator, licensing, service: the services
                  sim: the made-up traffic and cameras
test/             end-to-end tests, benchmark, databases and a recording server for the tests
```

## Known limits

- No TLS between the services of one installation and none on the two APIs. The APIs listen on loopback, and
  a reverse proxy has to add TLS and limit sign-in attempts. Between a site and its centre there is mutual
  TLS.
- A centre shows the alerts of its sites and can search there. It has no videos and no pictures of them, and
  the alerts are handled at the site.
- One server, one instance of every database. Losing the disk means restoring a backup, and the
  backup is not automated yet.
- Users and devices are managed on the command line only. No second factor, no directory.
- Alerts, their videos and the audit records are kept for good. How long they may be kept is for the
  site's rules, and nothing deletes them yet.
- Video is played from the recording, some seconds late. There is no live picture, no sound and no
  steering of cameras. ONVIF is used to find cameras and to ask for their streams, with a user name
  and a password; a camera that insists on HTTP digest is connected by its RTSP address.
- The video of an alert shows the first sighting. Later ones are in the recording.
- The appearance vectors are simulated. A real recognition model plugs in at the device API.

## Roadmap

- 0.5: installation without internet: Kubernetes on one server (k3s), a Helm chart, one bundle with every
  image, monitoring, backups
