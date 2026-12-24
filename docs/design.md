---
title: Design
audience: contributor
kind: design
status: current
summary: Why t10-deploy is a Go renderer with a module catalog, how modules provide and link, how secrets are kept, how Compose and Kubernetes are rendered, and what switching the quickstart, the demo and the local cluster found.
---

# Design

## Context

How the tool is obtained and run (binaries, releases fetched as data, `init`, `doctor`, `upgrade`, the manifests bundle) is the workspace's `openspec/changes/make-deploy-reusable/`; its requirements, once archived, are in `openspec/specs/deploy/`. This document is the design of the renderer.

See the workspace's `openspec/changes/archive/2026-12-10-add-deploy-config/proposal.md`, "Why"; its requirements are in `openspec/specs/deploy/`. The current state that shapes the approach:

- **Compose.** `t10-quickstart/compose.yml` (7 services) and `compose.all.yml` (22) repeat five services with different seed, database setup and `clients.yaml`. Light creates its databases through Postgres's `initdb.d` on a new volume. All runs a `databases` one-shot on every start. `compose.dev.yml` and `scripted/compose.yml` are overrides on top of Light.
- **The demo.** `deploy/edge/demo/gen.py` reads `compose.all.yml` as text, generates secrets into `~/.t10-demo/secrets.json`, edits `clients.all.yaml` with regexes and writes an override. Its flags (`--tool-gateway`, `--external-agents`, `--ops`, `--livekit`, `--prospects`) each patch several services.
- **The cluster.** `deploy/k8s/base` lists every component's `deploy/k8s/` as a resource. `overlays/local` adds infra, catalog components (`catalog/collab`, `catalog/memory`, `catalog/demo`), `components/ops` and `components/sandbox`, and about 150 lines of patches that do the same wiring as the Compose files. Image pins are in the overlay's `images:`. `scripts/build-pinned.sh` and four checks read them.
- **The services already allow this.** `auth-setup` creates a service account only when its secret is set. auth-server takes all three `LIVEKIT_*` settings or none. t10-knowledge and t10-sandbox treat `AGENT_CONTROL_URL` as optional. t10-automations needs only `AGENT_URL`, which can be a harness, and needs `AGENT_CONTROL_URL` only with a runner secret. The console requires `AGENT_CONTROL_URL`. The workbench treats a module in `MODULE_URLS` that doesn't answer as unavailable, not absent (workbench's `docs/module-visibility.md`). So leaving a module out is a matter of not naming it, and `deploy/profiles.md`'s rule "a new service never becomes a requirement of Light" holds.

## Goals / Non-Goals

**Goals:**

- One description of each module, used by both targets, so a module's wiring is written once.
- The rendered output is what people read and debug. It must look like files a person would write: no hidden runtime layer, no templating left in it.
- Each step can ship by itself: the quickstart first, unchanged for its users, then the demo, then the cluster.

**Non-Goals:**

- Being a general-purpose configuration language. Module files have a fixed format; anything they can't say is a renderer change, reviewed like code.
- Managing a running deployment's state (drift detection, partial rollouts, upgrades). `up` hands the output to Compose or kubectl and stops there.
- Changing any service. Where a module needs a setting a service doesn't have, it becomes a task in that service's repo.

## Decisions

### 1. A new public repo, `t10-deploy`, with a Go renderer run from an image

The renderer and catalog serve the public quickstart, the private workspace and private add-ons. They can't live in the workspace, which the public quickstart can't depend on. In the quickstart, the cluster target would make it carry knowledge of every component's Kubernetes layout. A repo of their own, public, fits: it carries only public images and placeholder development secrets, as the quickstart does.

Go, because every service and the workspace's tooling are Go, it builds a static binary for a small image, and it has YAML and Kustomize libraries. The image is published by `docker.yml` like every other. `./t10` in the quickstart is a short POSIX shell wrapper that runs that image with the config directory, `.env` and the state directory mounted. Rules: Go Dockerfile cross-compiling for `$TARGETARCH`, no build output committed.

Alternatives considered:
- **Python, like `gen.py`.** Simplest to write, but needs Python on the host, which the quickstart doesn't ask for today.
- **Compose profiles alone.** They switch services on and off but can't build `MODULE_URLS`, grant lists or `clients.yaml` from what's on, which is the real problem.
- **Helm, CUE or Jsonnet.** Each covers one target well, or both at the cost of a language every reader must learn. The output still has to be plain Compose and plain Kustomize, so they'd only replace the renderer, not the catalog.
- **In the workspace.** Private, so the quickstart couldn't use it.

### 2. A module file: a shared part, then one section per target

```yaml
id: knowledge
title: Document upload and search
requires: []                       # hard: modules it can't run without (core is implied)
links:                             # soft: only when the other end is on
  - with: control
    set: { t10-knowledge: { AGENT_CONTROL_URL: "{url:t10-agent-control}" } }
settings:
  vectors: { enum: [off, qdrant], default: off }
  qdrant_url: { type: string, required_when: "vectors == qdrant" }
database: knowledge
account: { name: t10-knowledge, secret: T10_KNOWLEDGE_SECRET }
provides:
  workbench: { id: knowledge, url: "{url:t10-knowledge}" }
  mcp: { server: knowledge, url: "{url:t10-knowledge}/mcp", audience: t10-knowledge, actions: [knowledge:read] }
services:
  t10-knowledge: { port: 18050, image: t10-knowledge, required_env: [DATABASE_URL, AUTH_ISSUER, AUTH_URL, AUTH_CLIENT_SECRET] }
compose:
  t10-knowledge: { ... }           # the Compose service, as compose.all.yml has it today
kubernetes:
  component: t10-knowledge/deploy/k8s
  env: { Deployment/t10-knowledge: [AUTH_CLIENT_SECRET, DATABASE_URL] }   # where shared settings land
```

Values are written with a small, closed set of references, resolved per target, and nothing else:

| Reference | Compose | Kubernetes |
| --- | --- | --- |
| `{url:<service>}` | `http://<service>:<port>` | `http://<service>.<ns>.svc.cluster.local:<port>` |
| `{public:<service>}` | `http://127.0.0.1:<port+offset>`, or the production URL | the host from `expose`, or the LoadBalancer address |
| `{secret:<name>}` | the dev value, or the generated one through an env file | a `secretGenerator` key, or an existing Secret |
| `{setting:<path>}` | the module's setting | the same |
| `{list:<collection>}` | a collection joined as the consumer needs (see 3) | the same |

There's no `if`, loop or expression language. A choice between two shapes (the sandbox's driver, LiveKit internal or external) is a setting with an enum, and each value names the fragment it adds.

The Compose fragments are moved, not rewritten, from `compose.all.yml`, so the first render can be compared line for line. The Kubernetes part points at each component's existing `deploy/k8s/` and patches only what the shared lists set.

### 3. Shared settings are collections that modules add to

Every setting that names several modules is built from one collection:

| Collection | Added by | Read by |
| --- | --- | --- |
| `workbench_modules` | `provides.workbench` | workbench `MODULE_URLS` |
| `mcp` | `provides.mcp` | each harness's MCP URLs, `GRANT_ACTIONS`, `GRANT_AUDIENCES`; auth runtimes; `TOOL_SERVERS` |
| `harnesses` | `provides.harness` (core: assistant on agent-pi, ti: ti on agent-ti) | `AGENT_URLS` on ai-gateway-agent, the voice worker and workbench; `agent-routes.json` pools and agents |
| `oauth_clients` | core (mac, mobile, workbench), console, ops | `clients.yaml` clients |
| `runtimes` | harness modules, automations, voice, ops | `clients.yaml` runtimes |
| `permissions` | memory (and any module with roles) | auth-server's permissions directory, and the cluster's `catalog/` components |
| `databases` | `database` | the `databases` one-shot / the cluster's database setup |
| `accounts` | `account` | auth setup's `*_SECRET` settings |
| readers lists, `EVENT_SOURCES` | `provides.lists` (console, control, core, the ops add-on) | `AUDIT_READERS` and `AUDIT_CONTENT_READERS` on the gateways, collab, automations and sandbox; the gateway's `MODEL_KEY_CHECKERS`; automations' `EVENT_SOURCES` |

A harness says which MCP servers it uses (agent-pi: collab; agent-ti: collab, knowledge, memory, workspace). Its grant and its auth runtime are its own audience plus the gateway's audiences when `gateway` is on, plus the audience and actions of each MCP server it uses that is on. The voice worker's and t10-automations' runtimes are the union of the harnesses they call. So one module file sets agent-ti's environment and auth-server's `clients.yaml` from the same data, which today are kept equal by hand (and aren't: agent-pi's grant names `t10-knowledge` with no knowledge URL).

With `tools` on, MCP URLs point at `ai-gateway-tools` (`/mcp/<server>`, or `/mcp/modules` for module servers such as memory, as `gen.py` does) and the tool audience is `ai-gateway-tools`. A harness's `with_tools` adds pool and entry keys then: agent-pi's pool gets `tools_via_gateway` and `tenant_config`, and its agent `customize`, so tenants may customize Pi Assistant only where the gateway can hold their tool list.

Services that read another's data admit it by account, from a list the data's owner holds: no shared keys. A module adds its account to a named list (`provides.lists`), and a service reads the list as `{list:audit_readers}`, built from the modules that are on, so a reader that isn't deployed is on no list. An empty list leaves the setting out.

### 4. The modules and what they need

From the services' config loading, not only from today's Compose files:

| Module | Services | Hard needs | Soft links |
| --- | --- | --- | --- |
| `core` | postgres, databases, seed, auth-server, t10-collab, agent-pi, workbench | – | – |
| `gateway` | ai-gateway-llm, ai-gateway-agent | core | moves agent-pi's model calls and workbench's agents onto it; `DASHSCOPE_API_KEY` for voice messages, a warning when unset |
| `control` | t10-agent-control, agent-routes | gateway | gateway reads tenant keys from it; agent-pi, agent-ti, knowledge, sandbox, automations get `AGENT_CONTROL_URL` |
| `tools` | ai-gateway-tools | gateway | moves harness tools onto it; the policy feed when control is on |
| `ti` | agent-ti, t10-agents | gateway | each MCP module that's on; control for tenant config; teammates need automations, noted |
| `knowledge` | t10-knowledge | core | ti, tools, control |
| `memory` | t10-memory | core | collab's `GROUP_READERS`; ti, tools |
| `automations` | t10-automations | core | collab (`AUTOMATIONS_URL`, `RUN_RESULTS`, and `EVENTS_FEED_URL` with `EVENT_READERS` for the feed of module events collab reads); `AGENT_URL` is ai-gateway-agent with gateway on, agent-pi without; control |
| `sandbox` | t10-sandbox, egress, runtime (Compose) | ti | control for the network ceiling |
| `voice` | livekit-server (when internal), t10-livekit-agent | core | `AGENT_URL` is ai-gateway-agent with gateway on, which places calls on a pool that takes them, agent-pi without; gateway for speech (`SPEECH_URL`), as the demo and cluster do |
| `console` | t10-console | control | – |
| `external-agents` | none; adds the `t10-runner` runtime, the `external` agent, `TOOLS_URL` on workbench | tools, automations, control | – |
| `ops` (t10-ops repo) | t10-ops, agent-sre | console, gateway | `t10-ops` on the audit readers lists |
| `sessions` (t10-sessions repo) | t10-sessions | control | ai-gateway-agent's `SESSIONS_URL`; harnesses' archive settings |

`control` needs `gateway` because control checks a tenant's model key through the gateway before storing it. The reverse, gateway without control, is Standard in `deploy/profiles.md`, with routes and keys from files: that profile isn't rendered yet (no routes-file settings in the catalog), so `gateway` on its own renders with `AGENT_URLS` routing, as Light does.

Each service's `required_env` list is checked by the catalog test (spec `deploy/modules`, "Module files agree…"). It's taken from the service's `internal/config` when the module file is written. Keeping it current when a service adds a required setting is that service's change's task. A later change can have each image publish its required settings so the test reads them.

### 5. Files besides the Compose file are rendered too

`clients.yaml`, `agent-routes.json`, `init-db.sql` and the permissions directory are built from collections and written beside the Compose file in `<out>/config/<name>/`, and the Compose services mount them from there. For the quickstart, `--out . --file compose.all.yml` writes into the repo; each config has its own folder (`config/t10-quickstart/`, `config/t10-all/`), so two configs can share an output directory. They're committed and checked for freshness. On Kubernetes the same files become ConfigMaps.

Light gets the `databases` one-shot too, instead of Postgres's `initdb.d`, so one database setup serves every config and a volume made before a module was added still gets its database.

### 6. Secrets: dev values in the catalog, generated ones in a state directory

Each secret a module declares has a `dev` value, today's placeholder string, used in `mode: local`. In `mode: production` the renderer generates it on first render into `<state>/secrets.json`, in the shapes `gen.py` uses (hex, base64, TOTP and signing keys made with the release's `authctl`), and reuses it after that. The secret names match `gen.py`'s keys, so the demo's existing `~/.t10-demo/secrets.json` is read as is and its data stays readable.

The renderer makes them itself in the same formats `authctl` does (a P-256 key as SEC 1 PEM, 32 random bytes in base64 for TOTP), so it never runs Docker from inside its container.

A secret may be `public` (LiveKit's API key, a key's name): made and kept the same way, but allowed in the output. On Compose, generated secrets reach services through an env file per service in the state directory, referenced by the rendered Compose file by absolute path. On Kubernetes, through a kustomization of `secretGenerator`s in the state directory that the overlay names as a resource. Nothing generated is written under the output directory (spec `deploy/config`). A value the person gives as `${NAME}` stays as it is in Compose output, which Compose fills in from `.env`; the renderer links the config's `.env` into the output directory so plain `docker compose -f .t10/compose.yml` finds it.

### 7. Kubernetes: each module's resources and components

`deploy/k8s/base` is split. A module names the kustomizations it applies (`resources`, usually its repo's `deploy/k8s/`), any Kustomize `Component`s (`components`, as `components/sandbox` and `catalog/*` already are), and infra kustomizations applied when that infra is internal (`infra`). Listing a component repo's own kustomization as a resource needs no change in that repo; only a piece that patches others has to be a Component. The renderer writes `.t10/k8s/kustomization.yaml` that names the base, the components of the modules that are on, the release's `images:`, the shared settings as `configMapGenerator` merges and the patches the local overlay hand-writes today, and the infra (`local-infra.yaml`'s Postgres, Redis and LiveKit when `internal`).

The components point at each component repo's `deploy/k8s/` through `components_root`, the folder holding the checkouts (the workspace, by default), as the overlay does today. Remote Kustomize refs pinned to a release's commits would let someone render without checkouts, but private repos make that a credentials problem: left for later.

A component whose manifests can't be used as they are (for example, one that hard-codes a sibling's address) gets a task in its repo during step 3, found by building each module alone. None is assumed.

### 7a. Clusters set up by hand

The local cluster was made by hand: each workload reads its database URL and account secret from its own Secret, and the data on it was made with those values. Rendering secrets for it would replace them. So a config says `infra.secrets: existing`, and the overlay sets no secret, except where a module's secret names the Secret and key holding it on a cluster (`gateway_default` in `ai-gateway-llm`).

Comparing the rendered local config with the old overlay found more that the design has to hold:

- On a cluster, agent-pi and agent-ti are StatefulSets whose replica name, part of every session ID, is the pod's name. A harness's replicas follow its pods there (`agent-pi-0`, reached at the pod's own address), and its Compose instance name and port are Compose's alone (`env_by_target`).
- Settings that come from `.env` on Compose (the providers and models behind the gateway, the audit store, speech tuning) live in the cluster's own config. Those settings name `targets: [compose]` and aren't used or checked on a cluster.
- Some manifests name no namespace (t10-docs, the voice worker's Service); t10-sandbox's name another. Module manifests go in a `base/` that sets the namespace, and a module with `own_namespaces` keeps its own.
- The cluster runs local builds of the release's commits. `local_builds` makes each image `<name>:<commit>` from the release, so the release stays the one pin set.
- Patches target by kind and name, since component manifests name their namespace and the overlay sets none.
- The platform's edge routes its hosts: `ingress: false`.

### 8. One release file

`t10-deploy/releases/<tag>.yaml` maps each image name to an immutable reference. The quickstart's release tag and the release file share a name. Moving pins becomes: edit the release file in `t10-deploy`, re-render the quickstart, run its `make ci` and bring `t10.all.yaml` up, tag both. The workspace's `make images` and `scripts/build-pinned.sh` read commits from the release file instead of the overlay. `livekit-server` gets a pinned tag in the release.

### 9. The comparisons that gate each step

Each step replaces hand-written files only after the rendered ones are compared, through `docker compose config` or `kustomize build`, so formatting doesn't count. Differences accepted now:

- **Both:**
  - every long-running service has `restart: unless-stopped`, as All's already did;
  - postgres and LiveKit are pinned by digest;
  - seed retries until Postgres answers, and waits on the `databases` one-shot;
  - `clients.yaml` has the mac and mobile public clients; the workbench client is named Workbench, needs a tenant, and its redirect URI is the published one only (the old extra ports go);
  - the rendered files live in `config/<name>/`;
  - a service waits on auth-server or collab where it needs them, and `depends_on` names only services that run.
- **Light:** the `databases` one-shot replaces the `initdb.d` mount; auth-server and workbench have no `LIVEKIT_*`.
- **All:**
  - LiveKit runs without `--dev`, with its keys given, as in production;
  - agent-pi gets `extra_hosts` for a local model server, as Light has;
  - LiveKit is pinned, bound to `127.0.0.1` and has a real healthcheck;
  - the sandbox is off in `t10.all.yaml`, with its README line saying how to turn it on;
  - agent-pi gets knowledge's URL, which its grant named without one, and its grant adds memory, reached through the tool gateway where one runs;
  - the `t10-ops-mcp` client and `agent-sre` runtime are in `clients.all.yaml` only with the `ops` module;
  - agent-pi's grant audiences and runtime are computed as in decision 3, so differences in the order of list entries are accepted;
  - the runtimes lose `tool_audience` and `exchangers` while the tool gateway is off (auth-server ignores them then);
  - auth setup gets no secret for modules that are off (the tool gateway's, the sandbox's);
  - the `t10.all.yaml` modules are the ones `compose.all.yml` ran, sandbox now off: gateway, control, ti, knowledge, memory, automations, voice and console.
- **Demo:** listed in `deploy/edge/demo/README.md`, "Moving a demo from gen.py".
- **Clusters:** listed in `deploy/k8s/README.md`, "From the hand-written overlays".

### How the module rules hold

- **One module, one service, one database:** the catalog follows the services as they are. A module file names its own services and database, and `t10-deploy` has no database.
- **Nothing reads another module's tables:** `t10-deploy` creates databases and nothing else, and reads no table.
- **Contracts are network-only:** the renderer only writes the URLs, audiences and actions services already use over HTTP and MCP.
- **Shared components use a module ID:** the renderer's code knows no module by name. Module files are data, and the collections are keyed by IDs from them. The one place a module name appears is the catalog's own files.
- **Anything two modules both need moves out:** the shared lists are the renderer's collections, not a file one module edits for another.
- **Public repos carry nothing private:** `t10-deploy` and `t10-quickstart` carry public images, dev placeholders and module files for public components. t10-ops and t10-sessions keep their module files in their own repos and come in through `module_paths`.

## Risks / Trade-offs

- **[The renderer becomes a second place to learn]** → The output stays plain Compose and Kustomize and is what people debug. Module files have a closed set of references and no logic. `t10 plan` explains every module and link.
- **[Module files drift from the services]** → `required_env` and the catalog test fail on a missing required setting. The no-dangling-names test fails on a link to a service that isn't there. A service change that adds a required setting updates its module file as a task, the same way it updates its docs today.
- **[Generated quickstart files surprise contributors]** → A header in each says it's generated and from which config. `make ci` names the config to edit when one is out of date.
- **[Testing every combination of modules]** → 12 catalog modules give 4096 combinations, but hard needs cut them to a few hundred valid ones. The render-and-parse test is fast; only the no-dangling-names and `config -q` checks run over all of them, and the full `up` runs on two configs in the quickstart.
- **[The demo switch loses data]** → The state directory is read as is. The rendered override is compared with `gen.py`'s before switching. `gen.py` stays in the workspace until the demo has run a week on the new config.
- **[The cluster switch breaks the local namespace]** → Build both and compare, as decision 9 says. Apply only the rendered overlay's differences, never a namespace restart (the Postgres PVC rule). The hand-written overlay stays in git until the switch is done.
- **[Kustomize components can't express a patch]** → Kustomize supports components merging ConfigMaps and patching workloads. Where one can't, the renderer writes a plain patch into the overlay, as the local overlay already does.

## Migration Plan

1. **t10-deploy and the quickstart.** Build the renderer and catalog, and a release file for the current pins. Render `t10.light.yaml` and `t10.all.yaml`, compare as in decision 9, then commit the generated `compose.yml`, `compose.all.yml` and `config/` with the wrapper and README. Tag the quickstart and the release together. Users who `docker compose up` see no change beyond the listed differences. Rollback: revert the quickstart commit, since the old files are the previous commit.
2. **The demo.** Write the demo's `t10.yaml`, adding `ops` from `t10-ops` through `module_paths`. Render it on this Mac with a copy of the demo's state directory, compare with `gen.py`'s override, then copy the rendered output and config to macminihost1. Per the demo's config-only rule, the host gets files and pulled images, never a checkout. Rollback: `demo.sh` with `gen.py`'s output, which stays in its state directory.
3. **The cluster.** Split the base, write `local.yaml` and `platform.yaml`, compare `kustomize build` of rendered and hand-written, then apply on the local cluster (namespace `t10`) after checking its state. Move `make images` and the checks to the release file. Delete the hand-written overlays last.

## Open Questions

- Whether each image should publish its required settings (for example at `/config/required`) so the catalog test reads them instead of a list in the module file. It doesn't change this change's specs, and can come with any later change.
- Remote Kustomize refs for rendering a cluster without checkouts. Answered when someone outside the workspace deploys to Kubernetes.
