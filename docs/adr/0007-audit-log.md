# 7. The audit log is a chain, and its end is kept elsewhere

Date: 2026-12-22. Status: accepted.

## Context

Who searched for whom, and why, matters as much as what they found. The log has to show it even
when the person who wants to hide something can write to the database.

## Decision

- Every record holds the hash of the one before it and a hash of its own contents. Changing or
  removing a record breaks the chain at that place.
- Cutting records off the end leaves a valid chain. So the hash of the newest record is copied to
  a NATS stream every minute, in another system with other credentials. That stream refuses
  deletes and purges.
- Before the next copy, the log has to show the record that was copied last. If it cannot, that copy
  stays the last one and an alarm goes off. Otherwise the cut would be forgotten as soon as the log is
  longer than it was, or when the service starts again.
- A search is recorded with its reason before it runs. If the record cannot be written, the
  search does not run. Changes are recorded in the same transaction as the change itself.
- The services can only add records. A trigger refuses every change, and whoever has the right to
  switch it off still breaks the chain.
- The auditor's own reading is recorded too. No other role can read the log.
- A login that nobody has is not written down, because people type their password into the wrong
  field.

## Consequences

- One record waits for another: the chain has a single lock. It is taken last in a transaction
  and held for one insert.
- Whoever controls both PostgreSQL and NATS can forge both. The next step is a copy on a machine
  that neither of them runs on, which belongs to the exchange between sites.
- Records added and cut off again within the same minute leave no trace.
- Checking reads the whole log. That is fine for years of a site's searches, and it is not
  something to run on every request.
