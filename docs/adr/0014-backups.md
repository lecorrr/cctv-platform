# 14. A backup is what the platform cannot get back by itself

Date: 2026-12-23. Status: accepted.

## Context

Four databases and a folder of videos are on one disk. Copying each with its own tool gives four formats
that fit only the version they came from, and four ways to put them back that somebody has to know at
three in the morning.

## Decision

- PostgreSQL is copied with `pg_dump`, first, so that everything its records speak of is in the parts that
  are copied after it.
- The detections are written as files, one for each day, in the form that they have on the event stream,
  with their vectors. ClickHouse and Qdrant are indexes of these events: putting them back is what the
  indexer does with the stream, through the same code. The name of a file has the number of its detections
  and vectors, so a day that has not changed is not written again.
- The stream itself is not copied. What it has that the databases do not is some seconds old.
- The settings with the passwords are part of the backup. Without them nobody can read what is sealed in
  the database.
- [restic](https://restic.net) keeps the copies: encrypted, each piece of data once, and with a check that
  reads another part of them back every day. We wrote no format and no cipher.
- A restore loads PostgreSQL into a database of its own, which takes the place of the present one only when
  it is complete. Then the services start. The detections come back while they work, the newest day first.
- What arrived after the backup is handled again if NATS still has it: the alerts of the lost hours are
  raised a second time, and a detection that was there counts once.
- A backup and a restore are records in the audit log. The restored log is shorter than the one before,
  which is what the platform takes for tampering. The administrator's restore says that this time it was
  not, in a record that stays.
- The backup refuses to run when a database has fewer detections of a day than the last backup. Then
  something was lost, and the backup must not learn that.

## Measured

The drill loses a demo with 123,000 detections, 390 videos and its passwords, and starts from the folder
with the backups. The platform works again after 20 seconds and has everything after 32. The hashes of
twelve tables are the same as before.

## Consequences

- What can be lost is a day of alerts and detections if the whole server is lost, and nothing if only a
  database is.
- The files of the detections stay on the server between two backups and need about as much room as Qdrant:
  a gigabyte for a million detections.
- A year of vectors takes hours to come back, because Qdrant builds its graph again. Nobody waits for it.
- Whoever has the folder and the password has everything. The password belongs in a safe.

## Not chosen

- **Copies of the volumes:** they fit only if everything is stopped, and they bring a damaged file back.
- **Replicas:** they repeat a mistake in milliseconds. A second server is for staying available and does
  not replace a backup.
