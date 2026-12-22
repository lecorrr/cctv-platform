# 3. Detections sorted by camera, plates in tables of their own

Date: 2026-12-22. Status: accepted.

## Context

A site with 200 cameras collects tens of millions of detections in the 92 days that they are
kept. Operators ask three kinds of question: what did these cameras see, where was this plate,
and which vehicle of this colour and class passed in this period. ClickHouse reads data in the
order it is sorted, so the sort key decides which question is cheap.

## Decision

- `detections` is sorted by (camera, time, id) and partitioned by day. Most searches name
  cameras, because a user sees only the cameras of their groups.
- A search without a plate walks back in time: the last day, then three days before it, then
  nine, until the page is full. The newest matches come first anyway.
- `plate_sightings` holds the same rows sorted by plate, filled by a materialized view.
- `plates` holds every distinct plate once ([ADR 4](0004-plate-search.md)).
- Expired detections leave as whole daily partitions (`ttl_only_drop_parts`).

## Measured

20 million detections, 200 cameras, 90 days, the newest 50 matches, median in milliseconds with
the filter cache off. Embedded engine 26.12 on two virtual cores, so only the comparison counts.

| Search | by camera | by hour | by time |
|---|---:|---:|---:|
| one camera, 1 day | 39 | 74 | **5** |
| 10 cameras, 7 days | **11** | 38 | 18 |
| one camera, 30 days | **28** | 90 | 139 |
| all cameras, last hour | 12 | **6** | **6** |
| all cameras, 30 days | 149 | 158 | **34** |
| all cameras, 90 days, 11 matches in all | 104 | 96 | **68** |
| all cameras, 30 days, walking back from the newest day | **16** | | |

The first row is the start of the query and not its reading: by camera the plan reads 2 of 1260
blocks for it.

| One plate, 90 days | median, ms |
|---|---:|
| in `detections` | 194 |
| in `plate_sightings`, daily partitions | 38 |
| in `plate_sightings`, monthly partitions | **10** |

## Consequences

- Sorting by time looked best for searches over all cameras. Walking back in windows gets the
  same effect with the camera key, and keeps the searches of a few cameras cheap.
- Rows with a plate are stored twice: 537 MB and 495 MB for the 20 million. That is the price of
  finding a plate in 10 ms instead of 194.
- A search for something rare over the whole period reads everything: 138 ms in the same test.
- A duplicate row lives until ClickHouse merges the parts, so every query says `LIMIT 1 BY id`.
