# cctv-platform

The backend of an on-premise video surveillance and vehicle search platform, for sites that
run on their own servers and may have no internet. Cameras and analytics servers report the
vehicles they see. Operators get an alert within a fraction of a second when a watched plate
passes, and half a minute later the video of that moment. Analysts search millions of detections
by camera, time, plate, colour and appearance, also when the plate was misread or was not read
at all, and play what the cameras recorded. Auditors see who searched and watched what, and why.
Several sites can have a centre, which looks for a plate at all of them.

![The page for operators: a list of new alerts, one of them open, with the misread character of its plate marked and the vehicle in its video](docs/page.png)

It is written in Go around NATS JetStream, with PostgreSQL, ClickHouse and Qdrant, and MediaMTX
for the video. The point is what happens on a bad day: services are killed in the middle of a
batch, the event stream restarts, a camera drops out in the middle of an alert, a device sends
everything twice, the line between a site and its centre breaks, somebody edits the audit log or a
video. The tests do all of that and then count.

It has reports, alerts, search, access and audit, video, licensing, the exchange between sites, and
the installation on a server without internet, with monitoring, backups, and a file for the vendor
when something is wrong. A small page in TypeScript shows that a frontend can be built on its API.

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
make page
```

This prints the address of the page for operators, and the password of the demo's users. The same in a
terminal:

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

More to try:

| Command | What it shows |
|---|---|
| `make search PLATE='*77*' MATCH=pattern` | a search in the detections, with a reason that goes into the audit log |
| `LOGIN=iryna make audit` | who searched for what, and whether the log is intact |
| `LOGIN=andrii make alerts` | the same alerts for an operator who may see the cameras of one group only |
| `make cameras`, `make discover` | since when the cameras are recorded, and which ones ONVIF finds |
| `make licence` | a licence as a customer gets it: asked for, signed and installed |
| `make status` | the stream compared with the search databases, and the alarms, each with its first step |
| `make monitoring` | the dashboard, at http://127.0.0.1:8484 |
| `make support` | the file for the vendor, and `make support-view FILE=...` what the vendor sees |
| `make backup-drill` | the demo burns down, comes back from its backup, and has to be the same |
| `make bundle` | the one file that installs all of it on a server without internet |

olena is a supervisor and may do everything but read the audit log. andrii is an operator who
sees the Bridge cameras only, and may neither search nor play recordings. iryna is the auditor.

`make help` lists the rest, `make down` stops everything and `make destroy` also deletes the data.

## On a server without internet

`make bundle` needs the internet once. The result is a file in `dist/` with Kubernetes ([k3s](https://k3s.io)), every
image, the Helm chart and the scripts, with a checksum of each and the signature of the vendor over them. It goes to the
site on a memory stick:

```bash
sudo ./install.sh
```

```bash
sudo cctv status
```

```
45120 detections in the stream since 2026-12-20 04:11:50
45120 in ClickHouse, 0 wait
45120 vectors in Qdrant, 0 wait
0 wait for the watchlist
0 dead letters
61 videos of alerts, 0 still to come, 0 without a recording
licence: valid, 12 of 50 cameras, Bridge until 2027-12-31
backup: the newest is from 2026-12-23 03:00:41
no alarms
```

There is no remote access to such a site, so it has to explain itself. Every alarm names the first step for somebody
who did not write the software, a backup is made every night and says when there is none, and `cctv support` packs
metrics, logs and the state of the databases into one file for the vendor, without a plate or a password in it.

CI plays all of this: it builds the file, installs it on a fresh machine, checks that nothing was fetched from the
internet, takes the databases away one by one, makes a backup and puts it back, updates, and goes back.

[docs/operating.md](docs/operating.md) is the manual for the administrator of a site: people, devices and cameras,
backups, updates, licences, and a centre for several sites.

## What runs

| Part | Its job |
|---|---|
| `ingest` | takes reports from devices, checks each detection, stores it in the stream before it answers |
| `alerter` | matches plates against the watchlist, look-alikes too, and raises alerts |
| `indexer` | writes detections to ClickHouse and appearance vectors to Qdrant |
| `recorder` | tells MediaMTX which cameras to record, and keeps the video around every alert |
| `api` | the operators' API: alerts with a live stream and their video, searches, recordings, watchlist, audit log, sites; and the page that uses it |
| `uplink` | connects this site to its centre, and does nothing without one |
| `centre` | what the sites connect to when this installation is a centre, and opens no port otherwise |
| NATS JetStream | the events, kept for 72 hours; one user per service with the rights it needs |
| PostgreSQL | users, cameras, watchlist, alerts, audit log; one role per service |
| ClickHouse | detections for 92 days |
| Qdrant | what the vehicles looked like, as vectors |
| MediaMTX | the video of the cameras, recorded for a day |
| Prometheus, Grafana | the metrics of 30 days, 19 alarms with their first steps, one dashboard |
| restic | the encrypted backups |
| `cctvctl` | the administrator's command: setup, status, users, devices, cameras, the licence, the centre and its sites, backups, the file for the vendor, checks of the audit log and the videos, dead letters |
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
13. [What a site without internet tells, and to whom](docs/adr/0013-what-a-site-without-internet-tells.md)
14. [A backup is what the platform cannot get back by itself](docs/adr/0014-backups.md)
15. [Kubernetes on one server, installed from one file](docs/adr/0015-kubernetes-on-one-server.md)
16. [The operators' page uses nothing that the contract does not promise](docs/adr/0016-the-operators-page.md)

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

## Checks

`make check` runs what needs no database: golangci-lint, the contract linters, the unit tests with the
race detector, the tests of the alarms and of the page, and the comparison of the Helm chart with
`compose.yaml`. `make test-integration` starts PostgreSQL, ClickHouse, Qdrant and MediaMTX in
containers and runs everything. `make smoke`, `make test-browser`, `make drill`, `make centre-drill` and
`make backup-drill` check a running demo from the outside, the second one with Chrome. CI runs all of
them, compares the generated code with the contracts and looks for known vulnerabilities.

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

Working on the code needs Go 1.27 and Node.js 22.18 or newer, for the contract tools and the page.

## Layout

```
api/              the contracts: OpenAPI for the two HTTP APIs, protobuf for the events and between the sites
cmd/              one folder per program
deploy/           configuration of NATS, MediaMTX and the databases; the scripts for the demo, backups, support and drills
                  chart: the Helm chart, bundle: the file for a server without internet, monitoring: alarms and dashboard
docs/             the manual for the administrator, and in adr/ the decisions
internal/         access, alert, audit, detection, exchange, licence, pki, plate, sealed, search, video, watchlist:
                  the rules, no I/O
                  bus, link, clickhouse, mediamtx, onvif, postgres, qdrant, videofiles: one adapter per system
                  ingest, alerter, recorder, relay, centre, uplink, operator, licensing, service: the services
                  backup, support: copies of the detections, and the file for the vendor
                  sim: the made-up traffic and cameras
test/             end-to-end tests, benchmark, databases and a recording server for the tests
web/              the page for operators: TypeScript in src, and what the compiler makes of it in static
```

## Known limits

- It has not run at a real site. The cameras, the traffic and the reader's mistakes are simulated.
- No TLS between the services of one installation. In Kubernetes the ingress controller adds it for operators
  and devices; with Docker Compose the two APIs listen on loopback and a reverse proxy has to. Limiting
  sign-in attempts per address is the proxy's job too. Between a site and its centre there is mutual TLS.
- A centre shows the alerts of its sites and can search there. It has no videos and no pictures of them, and
  the alerts are handled at the site.
- One server, one instance of every database. Losing the server means restoring last night's backup on
  another one, with the alerts and detections since then gone.
- An alarm is shown, and sent nowhere. The image of a site is for x86_64 only.
- Users and devices are managed on the command line only. No second factor, no directory. The page has nothing
  for auditors and for a centre with several sites, which have the API and `opcli`.
- Alerts, their videos and the audit records are kept for good. How long they may be kept is for the
  site's rules, and nothing deletes them yet.
- Video is played from the recording, some seconds late. There is no live picture, no sound and no
  steering of cameras. ONVIF is used to find cameras and to ask for their streams, with a user name
  and a password; a camera that insists on HTTP digest is connected by its RTSP address.
- The video of an alert shows the first sighting. Later ones are in the recording.
- The appearance vectors are simulated. A real recognition model plugs in at the device API.
