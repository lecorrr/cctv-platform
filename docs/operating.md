# Operating a site

For the administrator of one installation. Nothing here needs the internet.

On a server with Kubernetes there is the command `cctv`, which needs root. With Docker Compose the same programs run in
the folder of the repository:

| On a server | With Docker Compose |
|---|---|
| `cctv status` | `make status` |
| `cctv backup`, `cctv backups`, `cctv restore` | `make backup`, `make backups`, `make restore` |
| `cctv support` | `make support` |
| `cctv dashboard` | `make monitoring` |
| `cctv update FOLDER` | `git pull`, then `make up` |
| `cctv rollback` | `git checkout v0.4.0`, then `make up` |
| everything else, such as `cctv user add` | `docker compose run --rm ctl user add`, and `run --rm -T` when a file goes in or out |

## Installing

The server needs x86_64, 8 GB of memory, systemd, OpenSSL 3, and a disk with room for the video: a camera with 4 Mbit/s
fills 43 GB a day. The bundle is one file with everything else in it.

```bash
tar -xf cctv-platform-v0.5.0-amd64.tar
```

`README.txt` in the new folder says how to check who made it, before anything of it runs. Then:

```bash
sudo ./install.sh --check
```

```bash
sudo ./install.sh
```

This installs k3s, brings the images in, makes the passwords and starts the platform. What is where afterwards:

| Folder | What is in it |
|---|---|
| `/etc/cctv-platform` | `secrets.env` with the passwords, `values.yaml` with the other settings, the vendor's key |
| `/opt/cctv-platform` | the chart and the scripts of the installed version, and of the one before |
| `/var/lib/rancher/k3s` | the images, and in `storage` the data |

At first nothing outside of the server reaches the platform. It needs a name and a certificate for it:

```bash
sudo kubectl --namespace cctv create secret tls platform-tls --cert=platform.crt --key=platform.key
```

Put the name behind `host` and `platform-tls` behind `tlsSecret` in `/etc/cctv-platform/values.yaml`, then run
`sudo ./install.sh` again. It changes only what is different. Operators open that name in a browser, and devices report
to it, both over HTTPS.

A cluster that is there already works too, if its registry has the images: `./install.sh --existing-cluster`.

## Devices and people

```bash
sudo cctv device add -name 'gate server' -camera 'Gate 1=North' -camera 'Gate 2=North'
```

It prints the key of the device, which reports detections with it, and the ids of its cameras. `North` is a group of
cameras, and users see the cameras of their groups:

```bash
sudo cctv user add -login petro -role analyst -groups North
```

It asks for a password. The roles are operator, analyst, supervisor and auditor.

### Connecting a camera

A camera is registered once with the device that reports its detections, as `Gate 1` above. This asks the network which
cameras there are, through ONVIF:

```bash
sudo cctv camera discover
```

```
http://192.0.2.10/onvif/device_service                       Gate (H1)
1 cameras answered
```

The question goes to the network that the program itself is in. A container has one of its own, so with Docker Compose
`make discover` asks from the machine. On a server with Kubernetes the address has to be known.

The next one asks for the camera's password and connects the stream with the largest picture; `-profile` chooses another.
A camera without ONVIF is given with `-rtsp rtsp://192.0.2.10:554/stream` in place of `-onvif`.

```bash
sudo cctv camera connect -camera 'Gate 1' -onvif 192.0.2.10 -user viewer
```

`cctv camera list` says since when a camera is recorded, or why it is not. Recordings are kept for a day, or as long as
`recordingsMaxAge` in `values.yaml` says, `RECORDINGS_MAX_AGE` in `.env`.

## Day to day

```bash
sudo cctv status
```

```
45120 detections in the stream since 2026-12-20 04:11:50
45120 in ClickHouse, 0 wait
45120 vectors in Qdrant, 0 wait
0 wait for the watchlist
0 dead letters
61 videos of alerts, 1 still to come, 0 without a recording
licence: valid, 12 of 50 cameras, Bridge until 2027-12-31
backup: the newest is from 2026-12-23 03:00:41
ALARM since 2026-12-23 04:06:10, CameraNotRecorded: 1 of 4 cameras with video are not recorded
      "cctvctl camera list" says which one and why. ...
```

It compares the event stream with the two search databases and shows which alarms there are, each with its first step.
There is no mail and no phone in it: a site without internet has nowhere to send them, so somebody has to look, or a
centre does. `cctv dashboard` shows the history of the last 30 days.

- **Dead letters** are messages that cannot be processed. `cctv dead-letters list` shows them with the reason, and
  `cctv dead-letters replay` sends them through again after the fix.
- **A lost search database** is filled again from the stream: `cctv reindex events` for ClickHouse, `cctv reindex vectors`
  for Qdrant. That covers the last 72 hours, and a backup has the rest.
- **Tampering:** `cctv audit verify` checks the chain of the audit log, and `cctv videos verify` compares every video of
  an alert with its hash in that log.

## When something is wrong

```bash
sudo cctv support 24
```

This packs the last 24 hours into one file for the vendor: metrics, logs, the state of the databases and the server.
There are no plates, no logins, no videos and no passwords in it. It works while some of the databases are away, and
says what is missing.

The vendor opens it with `make support-view FILE=support-20261223-044512.tar.gz`, which shows the same dashboard as at
the site, for the time that is in the file.

## Backups

A backup is made every night at three, or as soon as the server is on again. `cctv backup` makes one now.

It has the users, the cameras, the watchlist, the alerts with their videos, the audit log, the detections and the
settings. It does not have the recordings of the cameras, the history of the metrics, and the detections of the seconds
before it. The copies are encrypted, and what did not change takes no room again. Seven days, five weeks and twelve
months are kept.

Two things are for you to do:

1. **Put them somewhere else.** At first they are on the disk of the server. `backupFolder` in `values.yaml` names a
   folder on another disk or on a network share, which belongs to the user 65532. `BACKUP_FOLDER` in `.env` is the same.
2. **Keep `BACKUP_PASSWORD` from `secrets.env` in a safe.** Without it nobody can read a backup. With it and the folder a
   new server gets everything back.

```bash
sudo cctv restore
```

It asks first, and then puts the newest backup in the place of everything that is here, or the one that is named, as
`cctv backups` lists them. The platform works again after less than a minute, and the detections follow while it does.
Alerts that came after the backup are raised again, as far as NATS still has their detections.

When the whole server is lost, a new one starts from the bundle and the folder with the backups:

```bash
sudo ./install.sh --from-backup /mnt/backup
```

It asks for `BACKUP_PASSWORD`. The name of the platform and its certificate are not in a backup, so they are set again as
after the first installation.

With Docker Compose it is `make restore` in a new folder, with `BACKUP_FOLDER` and `BACKUP_PASSWORD` in its `.env`.

## Updating, and going back

```bash
sudo cctv update cctv-platform-v0.5.1
```

It checks that the bundle comes from the same vendor as the installed version, and installs it. Meanwhile nothing gets
lost: devices repeat what was not confirmed. The command ends when everything works, or says what does not.

```bash
sudo cctv rollback
```

The previous version works with the newer tables, so nothing has to be put back. It takes back the settings of the
update too. With Docker Compose, `docker compose up --detach --remove-orphans` stops what is left of services that the
older version does not have.

## Licences

A new installation has a trial of 30 days with up to 16 cameras. After that it needs a licence, which is a signed file:
the site asks, the vendor signs, the site installs, and none of it needs a network. `make licence` plays both sides on
one machine. At a customer's it is three steps on two machines:

```bash
sudo cctv licence request > request.json
```

```bash
licensor issue -customer 'Bridge' -cameras 50 -until 2027-12-31 -features video < request.json > licence.txt
```

```bash
sudo cctv licence install < licence.txt
```

`cctv licence show` says how it stands. When a licence ends, there are 30 days of grace, and then the searches stop.
Alerts, their videos, recording and the audit log go on.

## Several sites

One installation becomes the centre. `centre.open: true` in its `values.yaml` opens the port 8483 to the sites
(`CENTRE_BIND` in `.env`), and the firewall should let in nobody else. The address is the one under which the sites reach
it, better a name than a number:

```bash
sudo cctv centre make -address centre.example:8483
```

A site joins with two files, which hold nothing secret. At the site:

```bash
sudo cctv uplink request > request.pem
```

At the centre:

```bash
sudo cctv site add -name Kyiv < request.pem > answer.json
```

At the site again:

```bash
sudo cctv uplink join < answer.json
```

It prints the fingerprint of the centre, which has to be the one that `cctv centre show` prints there. From then on a
watch entry with the scope `shared` is looked for at every site, and its alerts come to `GET /v1/site-alerts` and the
live stream of the centre. Users of the centre see a site when they are in the camera group with its name.
`POST /v1/searches/sites` searches them, unless the site has said `cctv uplink searches off`.

`cctv uplink show` at the site and `cctv site list` at the centre say how the two are doing. The licences of both need
the feature `exchange`.

A site whose database was put back from a backup has a shorter audit log than the centre remembers. The centre says so
until its administrator takes it as it is: `cctv site accept-log -name Kyiv`.

## Metrics

Every service has metrics for Prometheus on port 9090, inside the network of the platform. The alarms are in
[rules.yml](../deploy/monitoring/rules.yml), each with its first step, and [their tests](../deploy/monitoring/rules_test.yml)
say when they go off. Another Prometheus can read all of it from the one of the platform, through `/federate`.
