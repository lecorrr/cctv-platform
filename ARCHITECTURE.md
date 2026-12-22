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
| `bus` | streams, publishing, the worker that reads in batches, dead letters | rules above |
| `postgres`, `clickhouse`, `qdrant` | one database each, with its schema | rules above, never each other |
| `ingest`, `alerter`, `relay`, `operator` | the work of the services | rules, `bus`, databases, `service` |
| `service` | configuration, logs, metrics, health, a clean stop | |
| `cmd/*` | wiring | everything |

The first seven are the rules of the domain. They do no I/O, so their tests need neither a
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
| the whole server | after the start every service waits for what it needs and continues where it stopped | |

`make drill` goes through the first four rows and the last one on a running stack.

Every service reports `/readyz` with the reason when something that it cannot do without is
missing, and `/livez` as long as it runs. The API does not count the search databases among those,
because alerts matter more than searches.

Things that would fail silently are made to speak up: a full stream drops detections that nobody
has read (`consumer_lost_messages_total`), a message cannot be processed (dead letters), the audit
log was shortened (the copy of its head).

## Threat model

Who is expected to try something, what for, and what stands in the way.

| Threat | Answer |
|---|---|
| An operator looks up plates out of curiosity, or for somebody else | Only analysts and supervisors can search. Every search needs a reason of at least ten characters, and is in the log before it runs. |
| Somebody looks at cameras that are not theirs | Camera groups are part of every query. An id from another group answers 404, so ids cannot be probed. |
| Somebody with access to the database hides what they did | The log is a hash chain and its head is copied to NATS. Changed, removed and cut records show ([ADR 7](docs/adr/0007-audit-log.md)). |
| A stolen camera server reports made-up detections | Its key works for its own cameras only, and can be revoked. What it reported before is marked with its id. |
| Guessing passwords | Argon2id, at least 15 characters, a lock after five failures, the same answer for every refusal. The number of sign-ins per address has to be limited by the reverse proxy. |
| A service is taken over | Its database role and its NATS user can do only what the service does. ingest cannot read alerts, the alerter cannot read detections of the past, the API cannot create users. |
| A stranger on the network | Databases and NATS are reachable only inside the Compose network, which has no way out. |
| Reports or requests made to overload the platform | Limits on body size, detections per report, time range, plates per pattern and memory per container. |
| Prepared input | Queries use bound parameters. The contract is checked before the code runs. A device chooses its snapshot keys, so whoever opens such a key must treat it as untrusted. |

Accepted for 0.1: no TLS between the services, one ClickHouse user for reading and writing, no
second factor. Whoever controls the server controls the platform.

## How to add things

- **A new kind of event**, such as a person counted at a gate: a message in
  `api/proto/cctv/events/v1`, a subject below `detections.v1`, a parser in `ingest`, a consumer in
  `internal/bus`. Existing consumers do not see it, because they filter by subject.
- **A new search term:** a field in `search.Query`, a condition in `clickhouse.page`, the field in
  the contract. Measure it with `make bench` before it ships.
- **A new operation of the API:** the contract, `make generate`, the method, and a permission in
  `operator.permissions`. Without the permission it stays closed and a test fails.
- **A new database for something:** a package beside the others. If the rules have to import it,
  something is in the wrong place.
- **A change to the PostgreSQL or ClickHouse schema:** a new file in `migrations`. The previous
  version of the services has to work with it, or a roll back is not possible.
