# 13. What a site without internet tells, and to whom

Date: 2026-12-23. Status: accepted.

## Context

Nobody can log in to a site and look. When something is wrong there, the vendor gets a phone call from
somebody who is not a programmer, days after it began, and often after the containers were started again.
The site in turn does not want to hand out whose car the police are looking for.

## Decision

- Every installation runs Prometheus. Its history of 30 days says what was missing and when, also after
  the logs are gone. For that the services export what only their health checks knew before: which of their
  dependencies is there, how many errors they logged, and which version runs.
- The alarms are in the repository and part of every version. Each says in a sentence what to do first,
  and has a test in which it goes off. `cctvctl status` shows them, so nobody needs a mail server or a
  dashboard to see one.
- `make support` packs one file for the vendor: the state of the services and of the four databases, the
  metrics as text, the logs, and the containers with their restarts. It works while some of them are away,
  because that is when it is needed, and it names what it could not read.
- No plate, no login and no password is in that file, and this is not left to a filter at the end. The
  services log ids. PostgreSQL logs which statement failed and not with which values. ClickHouse hides
  plates in its log and in its journal of queries. The smoke test packs a file after searches and looks for
  plates. For passwords there is a filter as well: a file with one of them in it is left out.
- The vendor opens the file with `make support-view`: the same dashboard as at the site, over the metrics
  that came along.

## Consequences

- Prometheus costs less than 100 MB of memory and at most 2 GB of disk.
- Whoever has the file learns how many cameras, users and alerts a site has. That is what the vendor sells
  by, and the file goes to nobody unless somebody carries it.
- A number that nobody has read yet must not look like a bad one. "0 days left" would be an alarm at every
  start, so such a metric is not a number until it is known.

## Not chosen

- **Loki and OpenTelemetry** for logs and traces: two more things to run on one server, for logs that fit
  into 30 MB for each container.
- **Alertmanager:** it sends alarms somewhere, and here there is nowhere to send them to. A centre sees
  which of its sites have gone silent.
