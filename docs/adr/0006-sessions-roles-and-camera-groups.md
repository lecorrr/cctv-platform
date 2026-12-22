# 6. Server-side sessions, four roles, camera groups

Date: 2026-12-22. Status: accepted.

## Context

The users are operators on shifts, analysts, their supervisors and the people who check all of
them. A site has no internet and often no directory service. When somebody loses access, it has
to end at once.

## Decision

- A session is a random token. The database holds its hash, and every request looks it up. A
  signed token (JWT) would save that lookup, but it stays valid after the user is disabled.
- Passwords are hashed with Argon2id (64 MB, 3 passes) and have at least 15 characters. Five
  wrong ones lock the account for 15 minutes. A wrong login, a wrong password and a locked
  account get the same answer after the same time.
- Four roles: an operator handles alerts, an analyst also searches, a supervisor also edits the
  watchlist, an auditor reads the audit log and nothing else.
- What a user sees is limited by camera groups. The condition is part of every query. An alert or
  a detection from another camera answers 404, the same as one that does not exist.
- An operation without a rule is closed. A test compares the rules with the contract, and tries
  every operation with every role.
- Users and devices are managed on the server with `cctvctl`, not through the API.

## Consequences

- Every request costs one query by primary key.
- Locking lets an attacker lock somebody out by typing wrong passwords. On an internal network
  with an audit log that is the smaller evil.
- A device's key can be revoked and replaced. Ingest works from a copy of the device list, so a
  revoked key ends within 30 seconds; a new one works at once.
- There is no second factor and no directory yet.
