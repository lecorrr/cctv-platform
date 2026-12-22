# 9. A recording server that we steer and do not trust

Date: 2026-12-22. Status: accepted.

## Context

Cameras offer their video over RTSP, each maker a little differently, and drop out without
warning. Receiving that, putting packets in order and writing files that survive a power cut is a
project of its own. The platform needs the result: a recording of every camera, and any part of it
on request. A site has cameras of several makers, so their SDKs are the last resort.

## Decision

- MediaMTX receives and records. It is one program without dependencies, takes H.264 and H.265,
  and writes fragmented MP4, of which a power cut costs the last second.
- A fifth service, `recorder`, is the only one that steers it. The cameras are rows in PostgreSQL,
  and every five seconds `recorder` compares them with what MediaMTX has and adds, replaces or
  removes the difference. MediaMTX forgets its cameras when it restarts, and is told again.
- While PostgreSQL is away, `recorder` goes on with the cameras that it knows.
- The address of a camera holds its password. It is sealed with AES-256-GCM, with a key that the
  database does not have, and bound to the id of the camera, so nobody can move it to another row.
  The API cannot read it at all.
- ONVIF is used for two things: to find cameras (WS-Discovery) and to ask one for its streams. That
  is five SOAP calls, written here. The clock of a camera is often wrong, and it refuses a proof of
  the password that is far from its own time, so it is asked for the time first.
- The host that the administrator names is the host that gets connected, whatever address the camera
  gives for itself. Redirects are not followed. Otherwise a manipulated camera could make the server
  open connections inside the network, with a password.
- The rest of MediaMTX is switched off: no publishing, no RTSP, HLS or WebRTC server. The API of the
  platform fetches recordings from it with a user that may do nothing else.

## Consequences

- What MediaMTX says is checked. It calls every camera that it was told about `online`, also one that
  never answered, so the platform goes by `recording`. A cut can end early with the status 200, so a
  video is checked box by box before it is kept.
- `recorder` writes down at least once a minute how it finds each camera. When that is older than
  three minutes, the platform shows `unknown` and not the last good state.
- Nothing is encoded again, which is why one small server can record many cameras. It also means that
  a browser has to be able to play what the camera sends.
- A recording server for more cameras than one machine can take would be a second MediaMTX and a
  column that says which camera belongs to which.
- Going back to version 0.1 leaves the new tables and the recordings where they are.

## Not chosen

- **Receiving RTSP in Go ourselves**, with the library that MediaMTX is built on: full control, and a
  long way until it copes with real cameras as well.
- **ffmpeg per camera:** a process and its restarts for each one, and no index of what was recorded.
- **An ONVIF library:** `use-go/onvif` brings 13,000 lines for five calls, proves the password with
  the time of this machine, and was last changed in September 2024.
