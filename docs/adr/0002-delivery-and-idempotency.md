# 2. At-least-once delivery, and work that can be repeated

Date: 2026-12-22. Status: accepted.

## Context

A detection that got lost may be the one that mattered, and one that is counted twice makes the
numbers useless in an investigation. Devices repeat a report when the answer does not arrive,
services are killed in the middle of a batch, and NATS restarts. Exactly-once delivery between
different systems does not exist; only the effect can be made to happen once.

## Decision

- A device makes the id of a detection and repeats a report until it gets an answer. Ingest
  answers 202 only after JetStream has stored every accepted detection.
- JetStream drops an id that it has seen in the last ten minutes. This only saves work; nothing
  depends on it.
- Every consumer writes so that the second time changes nothing: ClickHouse merges rows with
  the same key and every query reads one row per id, Qdrant overwrites the point with the same
  id, and a sighting has the primary key (watch entry, detection).
- A message is acknowledged after its effect is stored. While a database is away the batch is
  kept and tried again, with growing pauses. A worker that is told to stop gives its unfinished
  batch back, so a restart does not hold up alerts.
- A message that can never succeed (it cannot be decoded, a constraint refuses it) must not
  block those behind it. The batch is halved until the message is alone, and then it goes to
  the dead letters with the reason. `cctvctl dead-letters replay` sends it through again.
- An alert and the news about it are written in one transaction: the news goes to an outbox
  table, and a relay publishes it. So nothing is announced that was rolled back, and nothing
  committed stays silent.
- The stream is limited by age and size and drops its oldest messages when it is full. Each
  consumer keeps its last position in a stream of its own. When the oldest message is beyond
  that position, `consumer_lost_messages_total` counts what was missed.

## Consequences

- The end-to-end test kills the indexer and the alerter, restarts NATS and repeats reports, and
  then accounts for every detection, vector and sighting.
- The position that NATS keeps for a consumer cannot show a loss: the server moves it along when
  it drops messages. The first version relied on it and would have stayed silent after a long
  outage. A test caught that.
- A dead letter keeps its message for 30 days. Someone has to look at them: the number is a
  metric, and an alarm on it belongs to the monitoring of each site.
- Alerts for detections that arrive late, after a site was cut off, are raised late. They carry
  the time the vehicle was seen.
