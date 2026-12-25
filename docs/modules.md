---
title: Modules
audience: consumer
kind: reference
status: current
summary: Every module a t10.yaml can turn on - what it runs, needs and links to, and its settings. Generated from the catalog.
---

# Modules

Generated from `modules/` by `go run ./cmd/t10-deploy modules --doc`: don't edit it by hand. [config.md](config.md) says how to turn modules on and give settings.

| Module | What it adds | Needs | Links to |
| --- | --- | --- | --- |
| [`core`](#core) | Workbench, sign-in, tasks and the Pi Assistant, calling your model provider directly. | - | - |
| [`gateway`](#gateway) | Model-call audit, the fast and smart aliases, provider fallback, voice messages and replica routing. | `core` | - |
| [`control`](#control) | Runtime routing, tenant agent settings and model keys, agent teammates and skills. | `core`, `gateway` | - |
| [`tools`](#tools) | Harnesses' tool calls through ai-gateway-tools - connectors, policy and the tool audit. | `core`, `gateway` | `control` |
| [`ti`](#ti) | agent-ti and its agents, with tenant customization and agent teammates. | `core`, `gateway` | `control`, `automations` |
| [`knowledge`](#knowledge) | Document upload and search for people and agents. | `core` | `gateway`, `control` |
| [`memory`](#memory) | Person, team and company memory for assistants. | `core` | - |
| [`automations`](#automations) | Scheduled and event-driven agent runs, and the firings that wake agent teammates. | `core` | `control` |
| [`sandbox`](#sandbox) | A sandbox for each Ti conversation, where it writes files and runs code. | `core`, `ti` | `tools`, `console`, `control`, `automations` |
| [`voice`](#voice) | LiveKit and the voice worker, for the Call button. | `core` | `control`, `gateway` |
| [`console`](#console) | Tenants, users, agent pools and every model call, for platform administrators. | `core`, `control` | - |
| [`external-agents`](#external-agents) | Coding agents outside t10, under t10-runner, as teammates that take tasks. | `core`, `tools`, `automations`, `control` | `console` |

## core

Workbench, sign-in, tasks and the Pi Assistant, calling your model provider directly.

Runs `postgres`, `databases`, `seed`, `auth-server`, `t10-collab`, `agent-pi`, `workbench`.

| Setting | Type | Default | |
| --- | --- | --- | --- |
| `model_base_url` | string | `${LLM_BASE_URL:?copy .env.example to .env and set it}` | Any OpenAI-compatible endpoint with streaming and tool calls. |
| `model_api_key` | secret | `${LLM_API_KEY:?copy .env.example to .env and set it}` | Your provider's key. |
| `model_api` | string | `${LLM_API:-chat-completions}` | chat-completions, or anthropic-messages for a Messages API endpoint. |
| `fast_model` | string | `${FAST_MODEL_ID:-gpt-4o-mini}` | The provider's name for the fast model. With the gateway on, the gateway's settings name it instead. |
| `smart_model` | string | `${SMART_MODEL_ID:-gpt-4o}` | The provider's name for the smart model, which serves chat. |
| `admin` | string | `felix@acme.example` | The first platform and tenant administrator's sign-in name. |
| `tenant_id` | string | `ten_acme` |  |
| `tenant_name` | string | `Acme` |  |
| `languages` | string | `${T10_LANGUAGES:-}` | The languages people may choose, the default first, such as zh-Hans. Empty offers all. |
| `time_zone` | string | `${T10_TIME_ZONE:-Asia/Shanghai}` | The business's time zone, such as America/New_York. The agents are told the date and time in it before each answer. |
| `partners` | string | `${T10_PARTNERS:-}` | on lets a tenant admin trust another app that signs people in. |
| `fake_oidc` | string | `${T10_FAKE_OIDC:-}` | on adds a fake OIDC provider to try partner sign-in with. Local only. |

## gateway

Model-call audit, the fast and smart aliases, provider fallback, voice messages and replica routing.

Runs `ai-gateway-llm`, `ai-gateway-agent`. Needs `core`.

| Setting | Type | Default | |
| --- | --- | --- | --- |
| `fast_model` | string | `${FAST_MODEL_NAME:-gpt-4o-mini}` | The provider's model behind the alias fast. |
| `smart_model` | string | `${SMART_MODEL_NAME:-gpt-4o}` | The provider's model behind the alias smart. |
| `fast_provider` | string | `${FAST_PROVIDER:-}` | A provider in the gateway image's config.llm.yaml for fast; empty is the core model endpoint. |
| `smart_provider` | string | `${SMART_PROVIDER:-}` | The same for smart, such as vendor-anthropic. |
| `anthropic_base_url` | string | `${VENDOR_ANTHROPIC_BASE_URL:-}` | The Anthropic-compatible vendor, for vendor-anthropic. |
| `anthropic_api_key` | secret | `${VENDOR_ANTHROPIC_API_KEY:-}` |  |
| `dashscope_api_key` | secret | `${DASHSCOPE_API_KEY:-dev-dummy-dashscope-key}` | Voice messages' speech to text goes through the gateway to DashScope, with this key. |
| `harness_fast_model` | string | `${FAST_MODEL_ID:-fast}` | The alias harnesses ask for, fast by default. |
| `harness_smart_model` | string | `${SMART_MODEL_ID:-smart}` |  |

## control

Runtime routing, tenant agent settings and model keys, agent teammates and skills.

Runs `t10-agent-control`, `agent-routes`. Needs `core`, `gateway`.

## tools

Harnesses' tool calls through ai-gateway-tools - connectors, policy and the tool audit.

Runs `ai-gateway-tools`. Needs `core`, `gateway`.

- The tool gateway has no tenant connectors or tool policy without control.

## ti

agent-ti and its agents, with tenant customization and agent teammates.

Runs `t10-agents`, `agent-ti`. Needs `core`, `gateway`.

- Ti has no tenant customization, model keys or teammates without control.
- Agent teammates take work only when automations is on.

## knowledge

Document upload and search for people and agents.

Runs `t10-knowledge`. Needs `core`.

- Knowledge has no AI search terms without the gateway.
- Knowledge has no per-tenant settings (such as AI search terms) without control.

| Setting | Type | Default | |
| --- | --- | --- | --- |
| `vectors` | off, qdrant | `off` | Word search needs nothing more. qdrant adds semantic search, with a Qdrant you run and an embedding model. |
| `qdrant_url` | string |  | Required when vectors is qdrant. Your Qdrant, such as http://qdrant:6333. |
| `qdrant_api_key` | secret |  | Required when vectors is qdrant. |
| `embedding_url` | string |  | Required when vectors is qdrant. An OpenAI-compatible /v1 for embeddings, such as the gateway's. |
| `embedding_api_key` | secret |  | A key for embedding_url; leave it out for the gateway, which takes knowledge's own service token. |
| `embedding_model` | string | `embedding` |  |
| `embedding_provider_model` | string |  | Required when vectors is qdrant. The provider's embedding model. |
| `embedding_dimensions` | number |  | Required when vectors is qdrant. |

## memory

Person, team and company memory for assistants.

Runs `t10-memory`. Needs `core`.

## automations

Scheduled and event-driven agent runs, and the firings that wake agent teammates.

Runs `t10-automations`. Needs `core`.

- A work group's trigger starts a task from another module's event only with automations on, whose feed of those events collab reads.
- Automations can't read teammates or decided approvals without control.

## sandbox

A sandbox for each Ti conversation, where it writes files and runs code.

Runs `sandbox-runtime`, `t10-sandbox`, `t10-sandbox-egress`. Needs `core`, `ti`.

- Workspaces stay offline without control, which holds each agent's network setting.
- Without automations no agent's call runs in a work item's environment.
- Sandboxes aren't Compose's own containers, so down leaves running ones - docker rm -f $(docker ps -q --filter label=t10.sandbox/managed=true)

On Compose, t10-sandbox mounts this host's Docker socket, which is root on the host: set `acknowledge: docker-socket` to run it. In production it also needs `allow_in_production: true`.

| Setting | Type | Default | |
| --- | --- | --- | --- |
| `network` | off, allowlist, public | `off` | Internet access from workspaces. allowlist or public lets a tenant admin turn it on per agent in Customize. |
| `acknowledge` | string |  | On Compose, docker-socket, to say you know t10-sandbox drives this host's Docker. |
| `allow_in_production` | boolean | `false` | On Compose in production, true to run it anyway on a host only you use. |
| `docker_gid` | string | `${DOCKER_GID:-0}` | The Docker socket's group, so the non-root service can use it - 0 on Docker Desktop, the docker group's id on Linux. |
| `site_keys` | string | `` | Remote sites that may connect, as name:sha256-hex of each site's key, comma separated. Empty, there are none and nothing listens on t10-sandbox's sites port, 18261. A site runs sandboxes and keeps their files elsewhere, with t10-sandbox's compose.site.yml; expose 18261 to it (the Service's sites port on a cluster; a Compose override here). |
| `tenant_sites` | string | `` | Tenants whose new workspaces go to a remote site, as tenant=site, comma separated. Existing workspaces stay where they are. |
| `runtime_sites` | string | `` | Runtime sites, which only run sandboxes, as names, comma separated, in order: every start is offered to each that is connected, and the site decides whether it has room (its own SANDBOX_SITE_MEMORY, SANDBOX_SITE_MAX_SANDBOXES and SANDBOX_SITE_PROFILES, set where it runs); otherwise it runs here. The files stay here. Each name needs a site_keys entry and can't be in tenant_sites. Replaces browser_sites and shell_sites. |
| `environment_classes` | json | `` | Kinds of environment a workflow stage may name, which work items get on environment hosts: a list of maps with name, system (macos or linux) and, for linux, image, and optionally cpu, memory, disk and browser; a macos class has checks, each a command and a regular expression its output must match, instead of an image. Empty, there are none, and a stage that names a class waits for one. Given as a list, it goes to SANDBOX_ENV_CLASSES as JSON. |
| `environment_hosts` | string | `` | Environment hosts, as names, comma separated: sites that run work items' environments (a Mac with t10-sandbox's macOS host, or a Linux machine with compose.site.yml and SANDBOX_SITE_HOST=true). Each needs a site_keys entry, and can't be in runtime_sites or tenant_sites. |
| `tenant_environments` | string | `` | How many environments one organization may have at once, waiting ones included; empty, 5. |
| `environment_wait` | string | `` | How long an environment may wait for room on a host before its stage stalls, such as 30m; empty, 30 minutes. |
| `environment_idle` | string | `` | How long an environment sits unused before its programs stop (its files stay), such as 30m; empty, 30 minutes. |
| `environment_lifetime` | string | `` | The longest an environment lives, whatever its item, such as 168h; empty, 7 days. |
| `host_grace` | string | `` | How long a host may be away before its environments count as lost, such as 10m; empty, 10 minutes. |
| `tenant_browsers` | string | `` | How many workspaces of one organization may have the web browser open at once (agents with 网页浏览 on); empty, 5. A browsing workspace used 200-530 MiB at its peak on the local cluster, under a 2 GiB limit. |
| `browser_memory_bytes` | string | `` | The memory limit of a workspace whose agent may browse, in bytes; empty, 2 GiB (2147483648). |
| `browser_pids` | string | `` | The process limit of a workspace whose agent may browse; empty, 1024. |
| `browser_idle` | string | `` | How long an unused browser stays open in its workspace, such as 5m; empty, 5 minutes. |
| `browser_time_zone` | string | `${T10_HOST_TIME_ZONE:-}` | The time zone the browser's pages see, such as America/New_York. Unset, the host's - in a local deployment the time zone of the machine t10-deploy runs on, otherwise that of the machine the browser runs on (a runtime site's own; UTC on Kubernetes, where its pods can't read the node's). |

## voice

LiveKit and the voice worker, for the Call button.

Runs `livekit-server`, `t10-livekit-agent`. Needs `core`.

| Setting | Type | Default | |
| --- | --- | --- | --- |
| `stt` | openai, qwen | `openai` | Speech to text for calls. |
| `tts` | openai, qwen | `openai` | Text to speech for calls. |
| `speech_api_key` | secret | `${OPENAI_SPEECH_API_KEY:-${LLM_API_KEY:-dev-dummy-key}}` | The key for openai speech; the model key when unset. |
| `speech_base_url` | string | `${OPENAI_SPEECH_BASE_URL:-https://api.openai.com/v1}` |  |
| `stt_model` | string | `${OPENAI_STT_MODEL:-gpt-4o-mini-transcribe}` |  |
| `tts_model` | string | `${OPENAI_TTS_MODEL:-gpt-4o-mini-tts}` |  |
| `voice` | string | `${QWEN_TTS_VOICE:-${OPENAI_TTS_VOICE:-alloy}}` | The voice, one the TTS has - alloy for OpenAI, Cherry for qwen. |
| `dashscope_api_key` | secret | `${DASHSCOPE_API_KEY:-dev-dummy-dashscope-key}` | The key for qwen speech. |
| `tts_timeout_ms` | string | `${TTS_TIMEOUT_MS:-8000}` | How long one sentence's speech may take. |
| `speech_via_gateway` | boolean | `false` | true sends calls' speech through ai-gateway-llm's realtime proxy, which picks each call's key by tenant. |

## console

Tenants, users, agent pools and every model call, for platform administrators.

Runs `t10-console`. Needs `core`, `control`.

## external-agents

Coding agents outside t10, under t10-runner, as teammates that take tasks.

 Needs `core`, `tools`, `automations`, `control`.
