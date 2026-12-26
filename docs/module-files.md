---
title: Module files
audience: contributor
kind: reference
status: current
summary: The format of a module file - services, needs, links, settings, secrets and what a module provides - and how an add-on in another repo ships one.
---

# Module files

Each file in `modules/` is one module, named after its `id`. The renderer reads them as data: its code knows no module by name except `core`. [../README.md](../README.md) says what modules are for; [modules.md](modules.md) is generated from these files.

```yaml
id: knowledge
title: Knowledge
summary: Document upload and search for people and agents.
order: 50                  # position in output and listings, after core
profiles: [full]           # the profiles that turn it on in `t10-deploy init` (standard, full)
requires: []               # hard needs; core is implied

settings:
  vectors: {type: enum, values: ["off", qdrant], default: "off", doc: ...}
  qdrant_url: {required_when: {vectors: qdrant}}

databases: [knowledge]
secrets:
  t10_knowledge: {shape: hex, dev: dev-only-t10-knowledge-service-secret-change-me}
accounts:
  - {seed_env: T10_KNOWLEDGE_SECRET, secret: t10_knowledge}

provides:
  workbench: {id: knowledge, service: t10-knowledge}
  mcp:
    - {server: knowledge, service: t10-knowledge, path: /mcp, audience: t10-knowledge, actions: [knowledge:read], via_tools: path}

links:
  - with: [control]
    env:
      t10-knowledge: {AGENT_CONTROL_URL: "{url:t10-agent-control}"}
    note: Shown by plan when control is off.

services:
  t10-knowledge:
    image: t10-knowledge   # a name in the release; or image_from: <setting>, for an image no public release pins
    port: 18050            # in Compose
    kube_port: 18050       # its Service's port on a cluster; default: port
    host_port: 8050        # published at this plus port_offset in local Compose
    required_env: [DATABASE_URL, AUTH_ISSUER, AUTH_URL, AUTH_CLIENT_SECRET]
    env: {...}             # both targets
    env_by_mode: {production: {...}}
    env_by_target: {compose: {...}}  # what only one target needs, such as a harness's port
    when: {setting: value} # runs only when its module's settings have these values
    compose: {...}         # the rest of the Compose service: healthcheck, volumes, depends_on, Compose-only environment
    kubernetes: {kind: Deployment, name: ..., container: ...}   # where its wired env lands; skip: true for Compose-only services

compose:                   # top-level Compose keys: volumes, networks, configs
  volumes: {}

kubernetes:
  resources: [t10-knowledge/deploy/k8s]   # relative to expose.kubernetes.components
  components: []
  infra: {}                # infra: a kustomization applied when that infra is internal
  own_namespaces: false    # true: its manifests name their own namespaces; they aren't moved into the deployment's
  patches: []              # Kustomize patches as written, for what env can't say (replicas, Service types)
  files: []                # rendered files to write beside the overlay, such as agent-routes.json
```

## References

Values may hold these references, and nothing else is evaluated:

| Reference | Compose | Kubernetes |
| --- | --- | --- |
| `{url:svc}` | `http://svc:port` | `http://svc.<ns>.svc.cluster.local:kube_port` |
| `{public:svc}` | `http://127.0.0.1:<host port>`, or `https://<public_host>.<domain>` | the same with the Service port, or the domain |
| `{issuer:svc}` | as `{public:...}`, with `localhost` in local mode | the same |
| `{ws:svc}`, `{ws_public:svc}` | the same as `ws://` or `wss://` | the same |
| `{secret:name}`, `{sha256:name}` | a secret, or its SHA-256 for `clients.yaml` | the same, through a Secret |
| `{db:name}` | that database's URL | the same, or a key of the existing Secret |
| `{setting:key}`, `{setting:module.key}` | a setting; `${...}` left for Compose | filled in |
| `{image:name}` | the release's pin | the same |
| `{list:modules}`, `{list:agents}`, `{list:agents_routed}`, `{list:replicas}`, `{list:grant_actions:svc}`, `{list:grant_audiences:svc}`, `{list:tool_servers}`, `{list:tool_module_servers}` | the shared lists, from what the modules that are on provide | the same |
| `{list:name}`, `{list:a+b}` | a list modules add to with `provides.lists`, or several joined; empty leaves the variable out | the same |
| `{mcp:server}`, `{mcp_server:server}`, `{tools}`, `{modules_mcp}`, `{router}` | where a harness reaches a server, directly or through the tool gateway | the same |
| `{file:name}` | a rendered file: `clients.yaml`, `agent-routes.json`, `init-db.sql`, `permissions` | a ConfigMap |
| `{bind}`, `{hostport:svc}`, `{dev}`, `{mode}`, `{name}`, `{ns}`, `{domain}` | the config's values | the same |
| `{state}` | the state directory, for a file there such as the demo's quota file | the same |

A value that is one reference to a whole number is written as a number, as Compose wants for `deploy.replicas`. A value that names something not deployed (`{mcp:memory}` with memory off) is left out, so the variable isn't set at all.

## What a module provides

| Key | Becomes |
| --- | --- |
| `workbench` | An entry in workbench's `MODULE_URLS` |
| `mcp` | MCP URLs on the harnesses that `use` the server, their grant actions and audiences, their `clients.yaml` runtimes, and `TOOL_SERVERS` when `tools` is on. `via_tools: modules` goes through `/mcp/modules`; `module: true` lists it in `TOOL_MODULE_SERVERS` |
| `harness` | A replica in every agent table, a pool and an agent in `agent-routes.json`, a `clients.yaml` runtime with the same grant as its environment. Its `with_tools` pool and entry keys are added when a tool gateway is on, such as `tools_via_gateway` |
| `lists` | Entries on named lists that other modules' settings read as `{list:name}`: readers lists (`audit_readers`, `audit_content_readers`, `model_key_checkers`) name service accounts, `event_sources` names `account=module:prefix`, `agent_account_actions` the actions an agent teammate's consent covers, which `clients.yaml` must allow. A module that reads a list it may leave empty declares it with `[]`, and a name no module declares is an error |
| `runtimes` | `clients.yaml` runtimes. `of: harnesses` is the union of every harness that is on, less `exclude`; `router: true` puts the router's audience first |
| `runtime_audiences` | Audiences added to another module's runtime |
| `clients` | OAuth clients in `clients.yaml`, written as there, with references |
| `permissions` | Permission catalog files for auth-server |
| `agents` | More agents in `agent-routes.json` |
| `model`, `router`, `tools` | The model gateway, the agent router and the tool gateway, which the lists above route through when they're on |

## Settings and secrets

A setting may name `targets: [compose]`: it's checked and used only there, and a value referring to it on another target is left out. A setting's `type` is `string` (the default), `number`, `boolean`, `enum` (with `values`), `list` (sent comma separated), `json` (a list or map in `t10.yaml`, or JSON text, sent as compact JSON, with `$` escaped on Compose) or `secret`. A secret is `{shape, dev, size}`; `public: true` makes one that's kept like a secret but may be written in the output (LiveKit's API key, a key's name); `kubernetes: {secret, key}` says which Secret holds it on a cluster with `infra.secrets: existing`, for workloads other than its owner. A harness's `pods` is how many StatefulSet replicas a cluster runs, each in the agent tables by pod name.

## Links

A link applies when every module in `with` is on and every setting in `when` has its value; with neither, it always applies. `env` sets variables on another module's services, replacing in place; `compose` patches Compose keys, appending to lists and merging maps. `note` is shown by `plan` when a module in `with` is off.

## Host access

`acknowledge.<target>` names a host access a module needs on that target: `plan` fails unless the module's `acknowledge` setting has that name, and in production unless the setting `production` names is true.

## Required settings

`required_env` lists what the service refuses to start without, from its `internal/config`. `make test` renders each module alone on both targets and fails when one of these is missing or empty.

## An add-on's module file

A repo outside this one keeps its module file in its own tree, such as `deploy/ops.yaml`, and a config names the directory under `module_paths`. The same format and checks apply; a module id that's already in the catalog is an error, naming both files. Its own images are named by settings (`image_from`), since a public release can't pin a private image; images it shares with t10, such as `agent-ti`, come from the release.
