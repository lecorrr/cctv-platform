# 10. The video of an alert is evidence

Date: 2026-12-22. Status: accepted.

## Context

Recordings take a lot of room and are deleted after some days. An alert may matter for months, and
then somebody asks what the camera saw and whether the file is the one from that day.

## Decision

- `recorder` cuts from ten seconds before the first sighting to twenty seconds after it and keeps
  the file apart from the recordings, whose deletion does not touch it.
- An alert says `pending`, `stored` or `missing` for its video. `missing` is an answer: the camera was
  away. Operators hear of it over the same stream as of the alert.
- When the camera dropped out in between, the piece with the sighting is kept, or else the one next to
  it, after waiting 45 seconds for the rest. The times say which part it is. An alert from before the
  camera was connected has no video.
- The row for the wanted video is written before anything is cut, and taken for half a minute at a
  time. A recorder that is killed leaves its work to the next one.
- A file gets its name after it was checked and written to the disk. Its SHA-256 goes into the audit
  log, in the same transaction as the state. The log is a chain ([ADR 7](0007-audit-log.md)), so a
  video cannot be exchanged by changing the file and the database. `cctvctl videos verify` compares.
- Watching the video of an alert is recorded in the audit log. The alert is the reason, so nobody is
  asked for one. Playing any other part of a recording needs a role that may search, and a reason, as a
  search does.

## Consequences

- The video comes about 25 seconds after the sighting. The alert does not wait for it.
- One alert has one video. A vehicle that stands in front of the camera for an hour has the rest in
  the recording, for as long as that is kept.
- The hash proves that the file is unchanged since it was stored, not that the camera showed the
  truth. Signed video, which some cameras offer, would be the next step.
- Nothing deletes the videos of alerts. A rule for that needs a state of its own, because a file that
  is gone counts as tampering now.
- The check of a file reads its structure and its length. A picture that is all black passes.
