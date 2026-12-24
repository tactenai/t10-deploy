---
title: Environment hosts
audience: operator
kind: guide
status: current
summary: How a deployment gets work items' environments - the sandbox module's environment_classes and environment_hosts, a host's key, and the host bundle for a physical Mac or a Linux machine.
---

# Environment hosts

A workflow stage may name an environment class, such as `macos-xcode` or `linux-build`. A work item at that stage gets an environment of that class, kept for the item across its stages: Ti's workspace tools run in it, and a teammate hosted by t10 runs its coding agent there under t10-runner. Environments run on environment hosts: a physical Mac, or a Linux machine with Docker. A host connects out to t10-sandbox's sites port (18261), as any remote site does, so it needs no inbound port. t10-sandbox's `docs/operations.md` ("Environment hosts") is the full guide; this page is what `t10.yaml` says and what goes on a host.

## In t10.yaml

```yaml
modules:
  sandbox:
    acknowledge: docker-socket          # on Compose
    site_keys: "mac1:${MAC1_KEY_SHA256},build1:${BUILD1_KEY_SHA256}"
    environment_hosts: mac1,build1
    environment_classes:
      - name: macos-xcode
        system: macos
        checks:
          - {command: xcodebuild -version, match: "^Xcode 16"}
      - name: linux-build
        system: linux
        image: ghcr.io/example/build:1
        cpu: 2
        memory: 4GiB
        disk: 20GiB
    # tenant_environments: 5            # live environments per organization, waiting ones included
    # environment_wait: 30m             # how long one waits for a host before its stage stalls
    # environment_idle: 30m             # unused this long, its programs stop; its files stay
    # environment_lifetime: 168h        # the longest one lives
    # host_grace: 10m                   # a host away this long loses its environments
  automations: on                       # firings get their item's environment through it
  external-agents: on                   # for teammates hosted by t10
```

- `environment_classes` is a list, written as YAML; it reaches t10-sandbox as `SANDBOX_ENV_CLASSES`, JSON. A `macos` class has `checks` (a command and a regular expression its output must match), which each Mac runs to learn which classes it can offer; a `linux` class has an `image`. JSON text works too, such as `${ENV_CLASSES}`.
- `environment_hosts` names hosts. Each needs its key's SHA-256 in `site_keys`, as a runtime site does, and can't also be in `runtime_sites` or `tenant_sites`.
- Make a host's key on the host, and give t10 only its hash, of the key without its newline: `openssl rand -hex 32 > host.key`, then `printf %s "$(cat host.key)" | shasum -a 256 | cut -c1-64`.
- Expose 18261 to the hosts: on a cluster, the t10-sandbox Service's sites port behind your ingress or load balancer as `wss://`; on Compose, an override that publishes it.
- A hosted runner reaches t10 at Workbench's public address (`T10_PUBLIC_URL`), through its host's proxy, which refuses private addresses: a deployment in `local` mode on `127.0.0.1` can't run hosted runners.
- Teammates' secrets (such as `GH_TOKEN`) are sealed with the generated `agent_secrets` key. `--rotate` makes a new one, after which stored teammate secrets can't be opened: set them again.

With `network: "off"` (the sandbox module's default) environments have no internet, and a hosted runner can't reach t10; use `allowlist` or `public`, and set each teammate's network in Customize.

## The host bundle

What goes on a host comes from the commits the deployment's release pins: t10-sandbox's and t10-runner's.

**A physical Mac** (not a VM; each environment is a throwaway macOS user):

| Piece | From |
| --- | --- |
| `t10-sandbox`, the macOS site binary (`darwin-arm64` or `darwin-amd64`) | t10-sandbox, `make site-darwin OUT=<dir>` |
| `t10-runner`, the macOS build, at `/usr/local/libexec/t10/t10-runner` | t10-runner's release assets |
| `ai.tacten.t10-sandbox-host.plist`, the launchd daemon, which runs the binary itself with `-env /etc/t10-sandbox/host.env` | t10-sandbox, `deploy/macos/` |
| `install-host.sh`, which installs the above as root, writes `/etc/t10-sandbox/host.env` and the key, and adds the packet filter anchor | t10-sandbox, `deploy/macos/` |

Install it with the key on stdin: `sudo ./install-host.sh -binary <dir>/darwin-arm64/t10-sandbox -name mac1 -url wss://<sites host>/v1/sites/connect -runner /usr/local/libexec/t10/t10-runner < host.key`. Before that, install Xcode and the command line tools, set the Mac never to sleep, and keep an admin logged in at the console. Run it again after an update, and after a macOS update replaces `/etc/pf.conf`. Then, at the Mac, give `/usr/local/libexec/t10/t10-sandbox` Full Disk Access (System Settings, Privacy & Security, Full Disk Access): macOS lets only such a process delete a user, so until it has it the host offers no class and says why in `/v1/sites`. The script signs the binary with a signing identity it makes on the Mac, so the access stays through updates it installs; under MDM, a privacy (PPPC) profile can give it instead.

**A Linux machine with Docker** runs t10-sandbox's `compose.site.yml` with `SANDBOX_SITE_HOST=true`, its name, the sites URL and its key:

```bash
SANDBOX_SITE_NAME=build1 SANDBOX_SITE_HOST=true \
SANDBOX_SITE_URL=wss://<sites host>/v1/sites/connect \
SANDBOX_SITE_KEY=$(cat host.key) \
docker compose -f compose.site.yml up -d
```

Set `SANDBOX_SITE_IMAGE` and `SANDBOX_IMAGE` to the images the release pins. Each environment is a container of its class's image, with a volume `t10-env-<lease>`; `SANDBOX_HOST_MAX` (2) is how many run at once.

`GET /v1/sites` on t10-sandbox shows each host with role `host`, the classes it offers, and its warnings.
