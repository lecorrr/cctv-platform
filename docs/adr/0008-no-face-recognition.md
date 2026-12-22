# 8. Vehicles only, no faces

Date: 2026-12-22. Status: accepted.

## Context

The same architecture would carry face vectors as easily as vehicle vectors: a different model
name and another collection. Platforms of this kind are asked for it.

## Decision

This project recognises vehicles. It has no faces, no names of drivers and no owners of plates,
and all its data is made up by a simulator.

Searching for people by face is a different kind of tool. It needs a legal basis, rules for who
may be on the list and who decides, a measured error rate per group of people, and a way to
contest a match. None of that can be settled in a public demonstration, and code that works
without it would be the wrong thing to show.

## Consequences

- What the design would need for it is visible in the vehicle search: reasons for every search,
  camera groups, a separate auditor, expiry, scores instead of verdicts.
- The appearance vector describes a vehicle. The contract has no field for a person.
