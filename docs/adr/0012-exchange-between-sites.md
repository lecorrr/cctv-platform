# 12. Sites call their centre, and every record has one owner

Date: 2026-12-23. Status: accepted.

## Context

Some customers have many sites, each with servers of its own, and a headquarters that looks for a plate
everywhere. The line to a site may be down for days. The site is often behind somebody else's firewall, which
opens nothing to the inside. And a site must never work worse because it belongs to a centre.

The headquarters need three things: every site looks for their plates, they hear of an alert on one of them,
and they can ask what the sites have seen.

## Decision

- **A centre is the same platform**, not another product. `cctvctl centre make` turns an installation into
  one. A service of its own, `centre`, then opens a port for the sites.
- **The site opens the connection.** Its service `uplink` calls the centre, and both sides ask each other over
  that one connection. No port is open at the site, and neither its databases nor its event stream can be
  reached from outside.
- **Both sides show a certificate** of the centre's own authority, over TLS 1.3 and before anything else is
  said. The key of a site is made there and never leaves it. The centre finds the site by that key, gives the
  connection the subjects of this site and no others, and cuts it when the site is removed. Certificates last a
  year and are renewed over the connection halfway, so a site may be away for months.
- **Every record has one owner.** The shared entries of the watchlist belong to the centre, an alert belongs to
  the site that raised it. The other side has a copy that it can only read. So there are no conflicts, nothing
  is merged, and no two clocks are compared.
- **Nothing is stored on the way.** Each side asks for what it does not have yet:
  - For the watchlist, the place where a site has stopped reading is a record of the centre's audit log. The
    log has one order and becomes visible in that order, so whoever reads on from there misses nothing.
  - For alerts, the site keeps beside each alert which version the centre has confirmed, and sends the newest
    one. However long the line is down, and however often an alert changes, it waits once.
- **Each side proves what it believes.** The site shows the hash of the record that it has read up to, and the
  alert that the centre has confirmed last. A centre that was restored from a backup does not know them. It says
  so, and gets or gives everything again. In the other direction the centre remembers the newest record of each
  site's audit log and asks to see it again: whoever rewrites the log of a site cannot rewrite that memory.
- **A search goes to the sites.** They answer from their own databases, after checking the question by their own
  rules and writing it into their own log. A site can refuse all searches of its centre. The answer names every
  site that was silent, because a search that leaves one out without a word is worse than none.
- Detections, pictures, videos and users never leave the site.

## Consequences

- The centre sees only alerts on its own plates. What else happens at a site is the business of the site.
- A search across the sites takes as long as the slowest of them, ten seconds at most.
- The centre keeps no copy of the detections. A site that burns down takes them along.
- A site that is restored from a backup raises the same alarm at the centre as a log that was rewritten,
  because nothing can tell the two apart. `cctvctl site accept-log` ends it, and the centre's log says who did.
- Whoever takes over a centre can add plates and search the sites that allow it, and both is written down at
  each site. They cannot reach into a site. Whoever takes over a site can lie about that site only.
- The two sides are updated at their own time, so the contract (`api/proto/cctv/exchange/v1`) may only grow. CI
  compares it with the one before.

## Not chosen

- **NATS leaf nodes**, the plan at first. They join the event streams of the site and the centre into one network,
  in which a single wrong permission would publish everything. Mirrored streams keep every event instead of the
  last state, and drop the oldest when a site is away for longer than they last. The centre does use NATS for
  the connection, as a library inside the service: it brings questions in both directions and permissions per
  subject, and that server knows nothing but the sites.
- **Replication by PostgreSQL**: it ties both sides to the same schema, and opens the database to the outside.
- **HTTP**, which every firewall knows: the centre could not ask a site without a second mechanism.
- **All detections in the centre**: it would make a register of the movements of everybody out of a tool that
  looks for certain vehicles, and it needs a line that many sites do not have.
