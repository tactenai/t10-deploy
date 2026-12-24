---
title: t10.yaml
audience: consumer
kind: reference
status: current
summary: The config file that says what a t10 deployment runs - target, mode, release, infra, exposure, modules and their settings - and what plan, render and up do with it.
---

# t10.yaml

One file says what a deployment runs. [modules.md](modules.md) lists every module and its settings.

```yaml
name: acme                 # the Compose project and the state directory; default: the file's name
target: compose            # compose or kubernetes
mode: local                # local (default) or production
release: v2026.12.10.3     # a pin set: built into the tool, cached, or fetched (docs/releases.md)
release_digest: 4f3a…      # optional: the sha256 the release file must have
namespace: t10             # kubernetes only

infra:
  postgres: internal       # or {url: "${PG}/{db}?sslmode=require"}, or {secret: t10-postgres} on kubernetes
  livekit: internal        # or {url: wss://livekit.example.com}
  secrets: generated       # or, on kubernetes, existing: every workload reads its own Secret

expose:
  compose: {bind: 127.0.0.1, port_offset: 20000}
  domain: example.com      # production: each web service at https://<host>.example.com
  public: {workbench: https://work.example.com}   # or name an address per service
  kubernetes: {components: ../..}                 # kubernetes: the folder holding the component repos

images: {postgres: postgres:17-alpine}   # an image other than the release's
local_builds: false                      # true: run <name>:<commit>, each release pin's local build

modules:
  ti: on
  knowledge: {vectors: off}
  sandbox: {acknowledge: docker-socket}
  memory: off

module_paths:                       # module files from other repos
  - ../t10-ops/deploy               #   a directory
  - {url: https://example.com/ops.yaml, sha256: 9c1d…}   #   or a file by address and digest
```

| Key | Default | |
| --- | --- | --- |
| `name` | the file's name, dots as dashes | Lower case letters, digits and dashes |
| `target` | required | `compose` or `kubernetes` |
| `mode` | `local` | `local`: fixed development secrets, ports on loopback, auth-server in dev mode. `production`: secrets generated once, public addresses, dev mode off |
| `release` | required | A pin set for every image: built into the tool, in the cache, or fetched from the release of that name ([releases.md](releases.md)) |
| `release_digest` | none | A sha256 the release file must have, as 64 hex digits, whichever way it was found; `upgrade --apply` keeps it current |
| `namespace` | `t10` | The Kubernetes namespace; in-cluster addresses use it |
| `infra.postgres` | `internal` | `internal` runs Postgres; `url` names one, with `{db}` where each service's database goes; `secret` names an existing Kubernetes Secret with one key per database |
| `infra.livekit` | `internal` | `internal` runs LiveKit with the `voice` module; `url` names one |
| `infra.secrets` | `generated` | `generated`: t10-deploy makes the secrets t10 needs (dev values in local mode) and keeps them. `existing`, on kubernetes: every workload already reads its secrets from its own Secret, as a cluster set up by hand does, so the overlay sets none, except where a module says which other Secret holds one |
| `images` | none | Image name to reference, in place of the release's pin |
| `local_builds` | `false` | Run each release pin's local build, `<name>:<commit>`, as a cluster without registry access does; the release still decides the commit |
| `expose.compose.bind` | `127.0.0.1` | The address published ports bind to |
| `expose.compose.port_offset` | `20000` | Added to each service's base port: workbench's 8083 becomes 28083 |
| `expose.domain` | none | Each web service's host is `<host>.<domain>`: `t10-auth`, `t10-workbench`, `t10-console`, `t10-livekit`. On kubernetes it also means an Ingress for each |
| `expose.public` | none | A public address per service, instead of the domain |
| `expose.kubernetes` | `loadbalancer` | `loadbalancer` publishes web services as LoadBalancer Services; `{domain, tls, ingress, components}` gives Ingress hosts. `components` names the folder holding the component repos' checkouts; leave it out when the release names a manifests bundle ([releases.md](releases.md#manifests-bundle)), and the public components' manifests are fetched instead. A module whose manifests aren't in the bundle (a private add-on) is an error that says to set `components`. `tls: ingress` adds a TLS block; `edge` (default) leaves TLS to whatever is in front; `ingress: false` renders no Ingress, where something else routes the hosts |
| `modules` | core only | `on`, `off` or a map of the module's settings, which turns it on |
| `module_paths` | none | Module files from other repos: a directory (relative to this file) or `{url, sha256}`, an https address of one `.yaml` file with the digest it must have. A URL with no digest is an error, because a module file can add services and grants. A file by address has no sibling files, so a module that names files beside itself comes by directory |

## Modules and their needs

`core` always runs; `core: off` is an error. A module turns on every module it needs, and `plan` says which one asked. Writing `off` for a module something that is on needs is an error, not fixed silently.

A soft link wires two modules only when both are on: with `ti` and `knowledge` on, Ti gets knowledge's tools; with `knowledge` off, `plan` notes that Ti has none.

## Settings and secrets

A module's settings are checked only when it is on: types, allowed values, and settings required by another setting's value (knowledge's `qdrant_url` when `vectors` is `qdrant`).

A secret is never written in the file. Write `${NAME}` and set `NAME` in `.env` beside the file or in the environment:

| Form | Meaning |
| --- | --- |
| `${NAME}` | Required: `plan` fails when it's unset |
| `${NAME:-default}` | Optional, with a default; the default may hold another reference |
| `${NAME:?message}` | On compose, checked when Compose starts: `plan` warns. On kubernetes, required, since nothing fills it in later |

On compose, `${...}` stays in the output and Compose fills it in from `.env`; the renderer links `.env` into `.t10/` so `docker compose -f .t10/compose.yml` finds it. On kubernetes the renderer fills it in, and secret settings go into a Secret.

The secrets t10 makes for itself (service accounts, session keys, signing and TOTP keys, LiveKit's key) are fixed development values in `local` mode. In `production` they're generated on the first render into `<state>/secrets.json` (`~/.t10/<name>/` unless `--state` says otherwise; the directory `0700`, files `0600`) and kept on every later render. `--rotate` makes new ones, which makes existing data unreadable: use it only on a new deployment. It also makes a new `collab_code_hooks` key, from which t10-collab derives every code host hook's secret, so every GitHub hook a work group has connected stops being taken until its owners add it again.

## Commands

| Command | Does |
| --- | --- |
| `plan` | Checks, prints each module that is on with its reason and services, notes, warnings and errors. Writes and starts nothing. Exits 1 on an error, 0 with only warnings |
| `render` | Every check `plan` runs; with none failing, writes the output under `.t10/` beside the file (compose) or `.t10/k8s/` (kubernetes), or `--out DIR`. `--file NAME` names the Compose file. `--check` (compose) renders in memory and fails, naming the files, when what's on disk differs |
| `up` | `render`, then `docker compose -f <file> up -d --wait`, or `kubectl kustomize --load-restrictor LoadRestrictionsNone <dir> \| kubectl apply -f -` |
| `modules` | Lists the catalog |

With the `./t10` wrapper, the renderer runs from its image; `./t10 up` renders in the container and starts the output on the host.

## Host access

On compose, the `sandbox` module mounts the Docker socket, which is root on the host: it needs `acknowledge: docker-socket`, and in production also `allow_in_production: true`. On kubernetes it runs each workspace as a Pod and needs neither.

## Environment hosts

Work items' environments, on a physical Mac or a Linux machine, are the sandbox module's `environment_classes` and `environment_hosts`: [environment-hosts.md](environment-hosts.md).

## On Kubernetes

The overlay lists each module's manifests (`kubernetes.resources`) in a `base/` beside it that puts them in `namespace`, except a module whose manifests name their own namespaces (t10-sandbox's workspaces); then the modules' Kustomize components, the release's images, and the wired settings as patches, each targeting its workload by kind and name. On a cluster each harness's replicas are its StatefulSet's pods (`agent-pi-0`), and settings only Compose needs (a harness's port and instance, the gateway's providers and audit store) stay out. Files a module names for people, such as `files/agent-routes.json` for `agentctl import` on a new cluster, are written beside the overlay. Apply it with `kubectl kustomize --load-restrictor LoadRestrictionsNone <dir> | kubectl apply -f -`: with generated secrets, the overlay names a kustomization in the state directory, outside it.
