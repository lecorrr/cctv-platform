# 15. Kubernetes on one server, installed from one file

Date: 2026-12-23. Status: accepted.

## Context

Docker Compose is right for a demo and for development. A customer's server needs more: programs that start
again and in any order, an update that waits until it works and can be taken back, rules about who may talk
to whom, and an installation by somebody who has a memory stick and no internet.

## Decision

- [k3s](https://k3s.io) on one server: one program that has the parts of Kubernetes in it, with an ingress
  controller, storage on the disk of the server and rules for the network that it enforces.
- One Helm chart, with few settings and a schema that refuses a misspelt one. It is installed with
  `helm upgrade --install --wait`, so an update is finished when everything is ready, and `helm rollback`
  takes it back. The previous version works with the newer tables, as before. A database starts again only if
  its own image or configuration changed.
- Compose stays. The chart mounts the same configuration files, both use the same images and the same
  scripts for backups, support and drills. A test compares the environment of every container in the chart
  with `compose.yaml`.
- The order of the start is nobody's concern: a service is ready when its databases answer and have the
  tables of its version. The setup is a job that waits for the databases.
- No pod runs as root, and none may talk to Kubernetes. The namespace enforces the strictest of the Pod
  Security Standards. A table in the chart says who may connect to whom, and everything else is refused.
- The databases are StatefulSets with one replica. An operator for each of them would be four more programs
  to understand, for clusters that a single server does not have.
- The administrator's programs run in a pod called toolbox, which listens to nothing. The command `cctv` on
  the server hides that.
- The file for a site has the images, k3s, Helm, the chart and the scripts, with checksums and an Ed25519
  signature. The first time a person compares the key with the one in the contract. Later the server that is
  already there decides: `cctv update` refuses a file that is signed with another key before anything in it runs.
- Only API groups that are stable are used: `v1`, `apps/v1`, `batch/v1` and `networking.k8s.io/v1`. So a
  newer Kubernetes is no reason to change the chart, and a site can stay on an old one.

## Consequences

- k3s takes memory of its own: its makers [measured](https://docs.k3s.io/reference/resource-profiling) 1.6 GB for a
  server with a small workload.
- One server is one point of failure, with Kubernetes as without. What it gives is order, not availability.
- The volumes are folders on the disk, and their sizes are wishes. The alarm about the disk is what counts.
- Two descriptions of the same containers can drift apart in what the test does not compare.

## Not chosen

- **Argo CD or Flux:** they fetch from a repository, and a site has none. What they are good for elsewhere,
  a server that shows what is installed and by whom, is `helm history` here.
- **A Kubernetes operator of our own:** there is nothing to watch and repair that a readiness check and a
  restart do not do.
- **systemd units without containers:** six databases and servers, each with its own packages for the
  distribution that the customer happens to have.
