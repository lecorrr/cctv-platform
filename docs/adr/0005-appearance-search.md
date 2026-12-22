# 5. The same vehicle without a plate: vectors in Qdrant

Date: 2026-12-22. Status: accepted.

## Context

Plates get covered, swapped or missed. Analytics on the camera side can describe how a vehicle
looks as a vector of numbers, and two sightings of one vehicle give vectors that lie close
together. "Show me what looks like this one" is then a search for neighbours, but always within
certain cameras and a period, and never beyond what the user may see.

## Decision

- Qdrant keeps the vectors. pgvector was the other candidate and would save a database. But it
  would put tens of gigabytes of vectors (a kilobyte for each detection) into the PostgreSQL that
  has to stay small and quick for alerts.
- Camera, time and model are indexed fields. Qdrant builds extra links for them, so a narrow
  filter does not cut the search off from the matches.
- The device names the model that made a vector, and vectors of different models are never
  compared. After a change of the model both live side by side until the old ones expire.
- Vectors are brought to length one when they come in. One without a direction (zeros, NaN) is
  refused at the edge.
- A search starts from a detection the user may see. The matches are read from ClickHouse, so
  there is one place that describes a detection.

## Measured

200,000 vectors of 256 numbers, 40 vehicles searched: the same vehicle came out on top 40 times
of 40, over all cameras, over ten and over one. The vectors are simulated, so this tests the
search and its filters, not a recognition model.

## Consequences

- One more database to run, back up and watch. The appearance search stops with it; plates,
  alerts and everything else go on.
- The similarity is a hint. The answer has a score and no yes or no.
- Qdrant has no rule for old data, so the indexer deletes expired vectors once an hour.
