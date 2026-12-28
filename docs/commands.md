---
title: Commands
audience: consumer
kind: reference
status: current
summary: Every t10-deploy command - install, init, doctor, plan, render, up, upgrade, down, status, logs, schema, modules - what it reads, writes and changes.
---

# Commands

```sh
curl -fsSL https://github.com/tactenai/t10-deploy/releases/latest/download/install.sh | sh
```

installs the binary for this machine into `~/.local/bin`, after checking it against the release's `checksums.txt` (`--version vX.Y.Z` picks one, `--dir` another folder). Nothing else is needed but Docker for Compose, or `kubectl` and a cluster. The image `ghcr.io/tactenai/t10-deploy` runs the same binary.

Every command reads `t10.yaml` in the current folder; `-f FILE` names another.

| Command | Does | Changes |
| --- | --- | --- |
| `init [--profile light\|standard\|full] [--target compose\|kubernetes] [--also a,b] [--yes]` | Asks which profile, target and extra modules, then writes a commented `t10.yaml` with the newest release this tool knows. `--yes` asks nothing. Refuses to overwrite a file. | Writes `t10.yaml` |
| `doctor` | Checks Docker (or kubectl and the cluster), the Compose version, that each published port is free, that each `${NAME}` the config uses is set, the Compose model key and loopback endpoint, that the release is available, and disk space. Each failure says what to do. Exit 1 if any fails. | Nothing (it renders into a temporary folder to learn the ports) |
| `plan` | Checks the config and shows what would run and why. | Nothing |
| `render [--out DIR] [--file NAME]` | Checks, then writes the deployment under `.t10/`. | Writes the output; production secrets in the state directory |
| `up` | Renders, then runs `docker compose up -d --wait` or `kubectl apply` on this machine. | As render, and starts it |
| `upgrade [--to RELEASE] [--apply]` | Renders the config at the current and the new release (default: the newest this tool knows) and prints which images change and what else differs. | Nothing, until `--apply`: then only the `release:` (and `release_digest:`) line, followed by `up` |
| `down [-v]` | Stops the deployment. On Compose, `-v` also deletes its volumes; on a cluster, `down` scales workloads to zero and `-v` deletes what the config applied, data included. | Stops it |
| `status` | Shows what is running (`docker compose ps`, `kubectl get pods`). | Nothing |
| `logs [--follow] [service]` | Shows a service's logs; on a cluster a service name is required. | Nothing |
| `schema [config\|module]` | Prints the JSON Schema of `t10.yaml` or of a module file. Each tool release also attaches them as `t10.schema.json` and `module.schema.json`. | Nothing |
| `modules` | Lists the catalog with each module's settings. | Nothing |
| `version` | Prints the tool's version. | Nothing |

`down`, `status` and `logs` read only the config and find the rendered output where `render` put it (`--out` and `--file` say where, if you used them); they work with the network down.

For Compose, `doctor` fails if the configured model API key is missing, blank or still the example placeholder. It never prints the key and does not verify credentials with the provider. If the model endpoint uses a loopback address (`localhost`, `127.0.0.1` or `::1`), use `host.docker.internal` for a model running on the Docker host, or a reachable service name instead. These checks use the core model settings after expanding their environment references (including a custom variable or `.env`), whether the gateway is enabled or not.

## Editor completion

Point an editor at the schema to complete and check `t10.yaml`. With the YAML language server, put this first in the file:

```yaml
# yaml-language-server: $schema=https://github.com/tactenai/t10-deploy/releases/latest/download/t10.schema.json
```

The schema checks keys and values the tool checks while reading a file. Whether the modules you turn on fit together is for `plan`.
