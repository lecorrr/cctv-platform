# 11. A licence is a signed file, and its end blinds nobody

Date: 2026-12-23. Status: accepted.

## Context

The platform is sold per camera and per feature, and it runs where no licence server can be asked. The
vendor needs to know that what was sold is what is used. The customer needs to know that an invoice in
the wrong inbox does not switch off the cameras at a bridge.

## Decision

- A licence is a text file: the terms as JSON, which people can read, and an Ed25519 signature below. The
  vendor's public keys are compiled into the platform. There can be several, so that a key can be
  replaced. The secret key and the program that uses it (`licensor`) never go to a site.
- It is made out to one installation, which gets its random id when it is set up. The site sends the
  vendor a small request, the vendor sends back the licence, and both fit on a memory stick.
- The signature is checked every time the licence is read, not only when it is installed. Changing the
  row in the database gains nothing.
- A field that this version does not know is refused, because it may be a restriction. A feature that it
  does not know is passed over.
- The audit log is the witness of the time. A licence is judged by the clock or by the latest time that
  the log has seen since the licence was first installed, whichever is later. So setting the clock back
  gains nothing, and neither does installing the same licence again.
- Without a licence there is a trial of 30 days with every feature and up to 16 cameras. After the last
  day of a licence there are 30 days of grace, in which only adding cameras stops.
- When that is over, the searches stop. Reports, alerts, their videos, the watchlist, recording and
  playing recordings go on, and so does the audit log: what warns an operator, and what belongs to the
  customer, is not a means of collecting a debt.
- Nothing that works is switched off by a licence that is too small. It is refused when it is installed.

## Consequences

- An administrator who builds the platform from its sources can remove the check. That is true of every
  check that runs on somebody else's machine. The aim is that no honest person exceeds a licence without
  noticing, and that nobody else can do it by accident.
- A copy of the whole installation has the same id, and nothing on the site can tell the two apart.
- A clock that once ran far ahead ends a licence early. A new one from the vendor cures it, because the
  log counts from its installation.
- The state of the licence is read once a minute. While PostgreSQL is away the last one holds.

## Not chosen

- **Binding to hardware**, such as a machine id or a TPM: a broken mainboard would then stop a site at the
  worst moment, and in a container most of these values are not real.
- **A key that unlocks the build:** one leak would open every installation, and nothing would say whose
  licence it was.
