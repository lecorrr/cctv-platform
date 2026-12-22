# 4. Misread plates are found by distance over the distinct plates

Date: 2026-12-22. Status: accepted.

## Context

A plate reader confuses 0 with O and 8 with B, and loses a character to dirt. In the simulated
traffic an exact search finds 93% of a vehicle's sightings. An investigator needs the rest, and
needs to see that they are guesses.

## Decision

- Plates are normalised at the edge: upper case, no separators, Cyrillic look-alikes turned into
  the Latin letters they look like. `аа 12-34 вв` and `AA1234BB` are the same plate.
- Three ways to search: exact, with wildcards (`*77*`, `AA12??BB`), and similar, which allows
  one or two characters to differ (Damerau-Levenshtein) or any number of characters that readers
  confuse. Every result says how many characters are off.
- The comparison runs over `plates`, where each plate stands once, and not over the detections.
- Before the comparison a substring search rules out most plates. The text is cut into one piece
  more than the characters that may differ, with a character left out between the pieces. One
  wrong, missing, extra or swapped character damages one piece at most, so any plate within the
  distance contains at least one of them.
- The watchlist does the same in memory for a live detection, only with the confusable
  characters, and only when the reader itself was unsure (confidence up to 0.9). An alert
  raised that way is marked as a look-alike.

## Measured

10 million detections of a million vehicles with simulated misreadings; 200 vehicles searched.

| Search | sightings found | plates of other vehicles per search |
|---|---:|---:|
| exact | 92.6% | 0.0 |
| similar, 1 character | 100.0% | 2.2 |
| similar, 2 characters | 100.0% | 74.8 |

| Finding the plates within the distance | median, ms |
|---|---:|
| 1 character, over 20 million detections | 2986 |
| 1 character, over 1.4 million distinct plates | 208 |
| 1 character, 3.3 million rows of `plates`, comparison only | 583 |
| the same with the substring search first | 92 |
| 2 characters, comparison only | 631 |
| the same with the substring search first | 207 |

## Consequences

- One character is the default. Two bring 75 other vehicles into every search, so the caller has
  to ask for them.
- The table grows with the number of different plates, not with traffic.
- An n-gram index was tried for the wildcards: 6.5 ms against 13 without it. That does not pay
  for the index.
- The simulated reader gets one character wrong at most, so 100% says that the search misses
  nothing it should find. It does not say how well it works with a real reader. That needs a
  confusion table made from the reader's own mistakes.
- A pattern that fits more than 1000 plates is refused with a request to be more precise.
