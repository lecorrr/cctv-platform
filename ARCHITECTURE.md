# Architecture

## Data flow

```mermaid
flowchart LR
    devices["Cameras and analytics servers"] -->|"reports over HTTP"| ingest
    ingest -->|detections| nats[("NATS JetStream")]
    nats --> alerter
    nats --> indexer
    alerter -->|"alerts and their news"| pg[("PostgreSQL")]
    pg -->|"outbox, sent by a relay"| nats
    indexer --> ch[("ClickHouse")]
    indexer --> qdrant[("Qdrant")]
    api --> pg
    api --> ch
    api --> qdrant
    nats -->|"live alerts"| api
    api -->|"HTTP and an event stream"| people["Operators, analysts, auditors"]
    cameras["Cameras"] -->|"video over RTSP"| mtx["MediaMTX and its recordings"]
    recorder -->|"which cameras to record"| mtx
    nats -->|"new alerts"| recorder
    mtx -->|"the time around an alert"| recorder
    recorder -->|"states of cameras and videos"| pg
    recorder --> files[("Videos of alerts")]
    files --> api
    mtx -->|"any part of a recording"| api
```

A detection's life:

1. A device sends a report of up to 500 detections with its key. `ingest` checks each one: the
   camera belongs to the device, the time is plausible, the plate can be a plate, the vector has
   a direction. Bad ones are listed in the answer and the good ones go on.
2. The good ones are stored in the stream `DETECTIONS`. Only then does the device get its 202.
3. `alerter` compares the plate with the watchlist, which it holds in memory. A match becomes an
   alert, or another sighting of an open alert when the same camera saw the same plate less than
   five minutes ago. The change and its message for the outbox are one transaction.
4. The relay publishes the message to `ALERTS`. Every API instance reads that stream and sends the
   alert to the operators who may see the camera. A client that lost the connection continues
   with `Last-Event-ID`, at any instance.
5. `indexer` writes the same detections to ClickHouse and their vectors to Qdrant, in batches of a
   second.

A search goes the other way: session, contract, role, camera groups, audit record, and only then
the database.

An alert's video:

1. MediaMTX records every camera that `recorder` told it about, all the time.
2. `recorder` reads `ALERTS`. For a new alert from a camera with video it notes in PostgreSQL which
   half minute is wanted: ten seconds before the first sighting to twenty after it.
3. When that time is over, it asks MediaMTX what was recorded. If the end is still missing it asks
   again, and after 45 seconds it takes what there is.
4. It cuts the piece out as MP4, checks that the file is whole, writes it to the disk and gives it its
   name. The state, the hash in the audit log and the message for the outbox are one transaction.
5. The alert goes to the operators again, now with its video. The API streams the file.

Several sites and a centre, each of them a whole platform:

```mermaid
flowchart LR
    subgraph site ["A site"]
        sitepg[("PostgreSQL")] <--> uplink
        sitech[("ClickHouse")] --> uplink
    end
    subgraph centre ["The centre"]
        centre_service["centre"] <--> centrepg[("PostgreSQL")]
        api2["api"] -->|"searches"| centre_service
    end
    uplink ==>|"opens the connection, TLS with two certificates"| centre_service
```

1. Every half minute, and as soon as something happens, `uplink` says how the site is doing, sends the newest
   state of the alerts that the centre has not confirmed, and asks what has changed in the shared
   watchlist.
2. The entries that it gets go into the site's own watchlist, marked as the centre's. From there on the
   `alerter` treats them like any others.
3. `centre` stores the alerts of its sites and announces them, and the API there shows them live.
4. When somebody at the centre searches the sites, the API asks each of them through `centre`, all at the same
   time, and the site answers from its own ClickHouse.

Why nothing gets lost or merged is in [ADR 12](docs/adr/0012-exchange-between-sites.md).

What keeps a site going that nobody can log in to:

```mermaid
flowchart LR
    every["Every service"] -->|metrics| prometheus["Prometheus: 30 days, alarms"]
    prometheus --> grafana["Grafana"]
    prometheus --> status["cctvctl status"]
    prometheus --> support
    dbs[("PostgreSQL, NATS, ClickHouse, Qdrant")] -->|"state, no content"| support["The file for the vendor"]
    logs["Logs"] --> support
    dbs -->|"what cannot be made again"| restic["restic, encrypted"]
    videos[("Videos of alerts")] --> restic
    restic --> elsewhere[("Another disk")]
```

## On a server

Docker Compose runs it for development and the demo, and a server gets Kubernetes: k3s, and one Helm chart. Both use the
same images, the same configuration files (`deploy/chart/files` are links to them) and the same scripts, which reach the
platform through the functions in `deploy/platform`. `make test-chart` renders the chart and compares every container
with its counterpart in `compose.yaml`.

| Kind | What |
|---|---|
| StatefulSet, one replica | `postgres`, `nats`, `clickhouse`, `qdrant`, `prometheus` |
| Deployment, one replica | the seven services, `mediamtx`, `grafana`, and `toolbox` for the administrator's programs |
| Job | `setup`, one for each revision: roles, tables, streams, the vector collection |
| NetworkPolicy | one for each program, all made from the table in `templates/network.yaml` |
| Secret | `cctv-secrets`, made by the installer and not by the chart, so that `helm get` shows no password |

Nothing depends on the order of the start. A service is ready when what it needs answers and the database has the tables
of its version, `helm upgrade --wait` waits for that, and `helm rollback` takes an update back, because the previous
version works with the newer tables. The reasons are in [ADR 15](docs/adr/0015-kubernetes-on-one-server.md).

## Packages

| Package | Owns | May import |
|---|---|---|
| `access` | what each role may do | |
| `plate` | normalising, look-alikes, patterns | |
| `watchlist` | which watched plate a read stands for | `plate` |
| `audit` | the chain of records and its check | |
| `detection` | a detection and its form on the stream | generated events |
| `alert` | an alert and its form on the stream | generated events |
| `search` | search terms, cursors, time windows | `detection` |
| `video` | which time belongs to an alert, which piece to keep, whether an MP4 is whole | |
| `sealed` | encryption of what the database must not know | |
| `licence` | what a licence grants, its signature, what holds after its end | |
| `exchange` | what a site and its centre tell each other, and the check of what the other one says | `alert`, `audit`, `search` |
| `pki` | the certificates by which the two know each other | |
| `bus` | streams, publishing, the worker that reads in batches, dead letters | rules above |
| `postgres`, `clickhouse`, `qdrant` | one database each, with its schema | rules above, no other adapter |
| `mediamtx`, `onvif`, `videofiles` | the recording server, the cameras' own interface, the videos on the disk | rules above, no other adapter |
| `link` | questions and answers over the connection of a site | |
| `ingest`, `alerter`, `recorder`, `relay`, `centre`, `uplink`, `operator` | the work of the services | rules, `bus`, `link`, adapters, `service` |
| `licensing` | how this installation stands, read once a minute | `licence`, `postgres` |
| `backup` | the detections as files, one for each day, and back again | `detection`, `search` |
| `support` | the file for the vendor, and metrics as text that Prometheus reads again | |
| `service` | configuration, logs, metrics, health, a clean stop | |
| `sim` | made-up traffic and cameras for the demo and the tests | rules above |
| `web` | the page for operators, in TypeScript, with types from the contract; for Go it is some files | |
| `cmd/*` | wiring | everything |

The first twelve are the rules of the domain. They do no I/O, so their tests need neither a
database nor a network. The linter (`depguard` in `.golangci.yml`) refuses an import that breaks
this table.

## When something fails

| What is away | What happens | What goes on |
|---|---|---|
| ClickHouse | the indexer keeps its batch and tries again; plate and detection searches answer 503 | reports, alerts, appearance vectors are stored |
| Qdrant | the same for the vectors; the appearance search answers 503 | everything else |
| PostgreSQL | the alerter keeps its batch and tries again; the API answers 503 | reports, from the known devices |
| NATS | ingest answers 503 and the device keeps its report; changes to alerts wait in the outbox | searches, handling of alerts |
| `ingest` | devices repeat their reports | alerts, searches |
| `alerter` or `indexer` | the work waits in the stream, for up to 72 hours | everything else |
| a camera | it shows as `offline` with the reason; an alert gets the piece that there is, or `missing` | the other cameras, all alerts |
| MediaMTX | nothing is recorded meanwhile; videos that are due wait for it; playing a recording answers 503 | alerts, searches, the videos of older alerts |
| `recorder` | MediaMTX goes on recording; cameras show as `unknown` after three minutes; videos are cut later, as long as the recording is kept | everything else |
| the line to the centre, or the centre | alerts for it wait in the database, one row each; plates that the centre added meanwhile come later; `cctvctl status` says since when | everything at the site, with the plates that it knows |
| a site, seen from the centre | it shows as offline after 90 seconds, and a search names it as silent | the other sites |
| `uplink` or `centre` | the same as without the line | everything else on both sides |
| the disk for videos | `recorder` tries again, `video_folder_free_bytes` shows it before | everything else |
| Prometheus | there are no alarms, and `cctvctl status` ends with that error in place of "no alarms" | everything else |
| the folder for the backups | the backup fails, and after 30 hours there is an alarm | everything else |
| the power | after the start every service waits for what it needs and continues where it stopped | |
| the whole server | another one gets last night's backup; what came since is gone, unless the centre has the alerts | the other sites |

`make drill` goes through the databases, NATS, MediaMTX, the cameras and the power on a running stack,
`make centre-drill` through the line, the centre and the site, and `make backup-drill` loses the server.

Every service reports `/readyz` with the reason when something that it cannot do without is
missing, and `/livez` as long as it runs. The API does not count the search databases among those,
because alerts matter more than searches.

Things that would fail silently are made to speak up: a full stream drops detections that nobody
has read (`consumer_lost_messages_total`), a message cannot be processed (dead letters), the audit
log was shortened (the copy of its head) or that of a site was rewritten (the centre remembers it), a camera sends nothing although the recording server calls
it online (`cameras_recorded`), a video breaks off in the middle (the connection is cut, so no client
takes half of it for the whole).

## Threat model

Who is expected to try something, what for, and what stands in the way.

| Threat | Answer |
|---|---|
| An operator looks up plates out of curiosity, or for somebody else | Only analysts and supervisors can search. Every search needs a reason of at least ten characters, and is in the log before it runs. |
| Somebody looks at cameras that are not theirs | Camera groups are part of every query. An id from another group answers 404, so ids cannot be probed. |
| Somebody with access to the database hides what they did | The log is a hash chain and its head is copied to NATS. Changed, removed and cut records show ([ADR 7](docs/adr/0007-audit-log.md)). |
| Somebody watches a camera out of curiosity | Operators get the video of alerts only. Any other part of a recording needs an analyst or a supervisor and a reason, and is in the log before it plays. |
| Somebody exchanges the video of an alert | Its SHA-256 is in the audit log. `cctvctl videos verify` finds a file that was changed or removed, and changing the hash as well breaks the chain ([ADR 10](docs/adr/0010-video-of-an-alert.md)). |
| Somebody reads the cameras' passwords in the database or in a backup of it | They are sealed with a key that is only in `.env`. The API may not even read the sealed text. |
| A manipulated camera, or a stranger who answers a search for cameras | The administrator names the camera and the host. The server connects to no other host, follows no redirects and never sends the password itself over ONVIF. |
| A customer adds cameras that were not paid for, or sets the clock back | The licence is signed, bound to the installation and checked at every reading. The audit log knows the latest time that there has been ([ADR 11](docs/adr/0011-licences.md)). Whoever builds the platform from its sources can remove the check. |
| A stolen camera server reports made-up detections | Its key works for its own cameras only, and can be revoked. What it reported before is marked with its id. |
| Guessing passwords | Argon2id, at least 15 characters, a lock after five failures, the same answer for every refusal. The number of sign-ins per address has to be limited by the reverse proxy. |
| A service is taken over | Its database role and its NATS user can do only what the service does. ingest cannot read alerts, the alerter cannot read detections of the past, the API cannot create users. |
| A stranger at the port for the sites | It opens only at a centre. Without a certificate of that centre the connection ends before a word is said, and so it does with one of a site that was removed ([ADR 12](docs/adr/0012-exchange-between-sites.md)). |
| A site is taken over | It can speak for itself only: it can neither hear nor say anything for another site, and does not learn which there are. It knows the shared plates, because it has to look for them. |
| The centre is taken over | It cannot reach into a site: no port is open there. It can add plates and search, both is in the log of each site, and a site can switch searches off. |
| Somebody exchanges the files with which a site joins | Both programs print a fingerprint of the centre's authority, for the two administrators to compare. The files themselves hold nothing secret. |
| The administrator of a site rewrites its audit log | The centre remembers the newest record and asks to see it again. |
| A stranger on the network | Databases and NATS are reachable only inside the Compose network, which has no way out. MediaMTX is also in a second network, from which it reaches the cameras; it publishes no port and asks every caller but Prometheus for a password. In Kubernetes a table says which program may connect to which, and nothing else gets through. |
| Somebody breaks into a container | It does not run as root, cannot write to its own disk, has no way to Kubernetes, and reaches only the databases that its program needs. |
| Somebody exchanges the installation file on its way | It is signed. The installed version checks an update with the key that it knows, before anything in the update runs. The first time a person compares the key with the contract. |
| The vendor learns what a site is looking for | The file for the vendor has numbers, ids and logs, and no plate, login or password. A test searches it for plates ([ADR 13](docs/adr/0013-what-a-site-without-internet-tells.md)). |
| Somebody finds a disk with backups | They are encrypted, and the password is not on it ([ADR 14](docs/adr/0014-backups.md)). |
| Somebody puts an old backup back to hide what they did | The restore is a record in the audit log, with the snapshot it came from. Done by hand, past the program, it looks like what it is: a log that was cut. |
| Reports or requests made to overload the platform | Limits on body size, detections per report, time range, plates per pattern and memory per container. |
| A device reports a plate or a name that is a piece of a program | The page puts text in as text, and its content security policy runs nothing that is not part of it ([ADR 16](docs/adr/0016-the-operators-page.md)). |
| Another site that an operator has open sends requests to the platform | There is no cookie that the browser would add, and the token is known to the page alone. |
| Prepared input | Queries use bound parameters. The contract is checked before the code runs. A device chooses its snapshot keys, so whoever opens such a key must treat it as untrusted. |

Accepted for now: no TLS between the services of one installation, one ClickHouse user for reading and
writing, no second factor. RTSP and ONVIF are not encrypted unless the camera offers it, so cameras belong into a
network of their own. Whoever controls the server controls the platform.

## How to add things

- **A new kind of event**, such as a person counted at a gate: a message in
  `api/proto/cctv/events/v1`, a subject below `detections.v1`, a parser in `ingest`, a consumer in
  `internal/bus`. Existing consumers do not see it, because they filter by subject.
- **A new search term:** a field in `search.Query`, a condition in `clickhouse.page`, the field in
  the contract. Measure it with `make bench` before it ships.
- **A new operation of the API:** the contract, `make generate`, the method, and a permission in
  `operator.permissions`. Without the permission it stays closed and a test fails.
- **A new part of the page:** a view in `web/src`, and in `main.ts` the permission that shows it. `make build-page`
  compiles it, and `make test-browser` should use it once.
- **A camera that speaks something else** than RTSP: if MediaMTX can fetch it, only `parseStream` in
  `cmd/cctvctl` has to allow the address. A maker's SDK would be a program that offers RTSP.
- **Another recording server:** a package with the methods of `mediamtx.Control` and
  `mediamtx.Recordings`. Nothing else knows how MediaMTX is spoken to.
- **A feature that is sold on its own:** a name in `licence.Features`, and the place that asks for it: for an
  operation of the API a line in `operator.licensed`. Licences that were issued before do not include it.
- **Something new between the sites and the centre:** a message in `api/proto/cctv/exchange/v1`, who owns the
  record, and by what each side knows what the other one has. The other side may be older, so a question that
  it does not know must not be an error that stops the rest.
- **A new database for something:** a package beside the others. If the rules have to import it,
  something is in the wrong place.
- **A change to the PostgreSQL or ClickHouse schema:** a new file in `migrations`. The previous
  version of the services has to work with it, or a roll back is not possible.
- **A new service:** in `compose.yaml` and in `templates/services.yaml`, its connections in the table of
  `templates/network.yaml`, its name in `prometheus.yml` and in `$services` of `deploy/platform.sh`. `make test-chart`
  says what was forgotten in the chart.
- **A new alarm:** a rule with a `summary` and a `first_step` in `rules.yml`, and a test in which it goes off. If nobody
  can say what the first step is, it is a graph and not an alarm.
- **Something that a backup has to know:** a table comes along by itself. Anything outside of PostgreSQL needs a place in
  `backup collect` and in `restore`, and a line in `inventory.sh`, which is what `make backup-drill` compares.
