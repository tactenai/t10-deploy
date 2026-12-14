---
title: Releases
audience: contributor
kind: guide
status: current
summary: How a release pins every image, where a tool finds it (built in, cached or fetched), and how to move a pin so the quickstart and the cluster run the same set.
---

# Releases

A release, `releases/<tag>.yaml`, names every image a deployment can run, each by a `sha-` tag (the commit it was built from) or, for a third party's image, by digest. Both targets take every image from it, so the quickstart, the demo and the local cluster run the same set when they name the same release. A moving tag such as `latest` fails `make test`.

```yaml
release: v2026.12.10.3
images:
  workbench: ghcr.io/tactenai/workbench:sha-07fe21f
  postgres: postgres:17-alpine@sha256:69bacad2…
```

## Moving pins

1. Copy the newest release to `releases/<new tag>.yaml`, with `release:` set to the new tag: `vYYYY.MM.DD`, with a `.N` suffix for a second one that day.
2. Point each moved image at a `sha-` tag of its repo's `main` that `ghcr.io` has. For a third party's image, take the digest with `docker buildx imagetools inspect <image>:<version>` and write `<image>:<version>@<digest>`.
3. `make ci` here, then in t10-quickstart change `release:` in its configs, re-render and run its `make ci`, and bring `t10.all.yaml`'s output up.
4. Tag this repo and the quickstart with the same tag.

A module that runs a new image adds the image to the release in the same change; `make test` fails while any catalog module's image is missing from the newest release.

## Where a tool finds a release

A release is data. `release: <tag>` in a `t10.yaml` is looked for in this order:

1. **Built in.** Each tool build embeds the releases that existed when it was built, so it works offline for those.
2. **The cache**, `~/.t10/cache`, where an earlier fetch left it. A cached file is checked against its digest every time it's read.
3. **Fetched** from `https://github.com/tactenai/t10-deploy/releases/download/<tag>/<tag>.yaml`, checked against `<tag>.yaml.sha256` beside it, then cached. `T10_RELEASES_URL` replaces the base address, for a mirror.

If none works, `plan` says which release is missing and that the network can't be reached, and writes nothing. A file that doesn't match its checksum is never used or cached. `plan` prints which of the three supplied the release.

So **a new release needs no new tool**: a tool built last month runs `release: v2026.12.12` once it can fetch it. To make a deployment reproducible even if a published file were replaced, set `release_digest:` in the config.

The checksum sits beside the file it protects, so it guards against corruption, not against someone who can replace both; `release_digest` closes that gap for one deployment, and signing releases is a later change.

## Two tags

| | Looks like | Changes | Published as |
| --- | --- | --- | --- |
| **Tool** | `v0.1.0` | The program: commands, renderer, catalog | Binaries, `checksums.txt`, `install.sh` and the schemas, by `release.yml`; the image, by `docker.yml` |
| **Release** | `v2026.12.11` | Which image every module runs | `<tag>.yaml` and `<tag>.yaml.sha256`, by `data-release.yml` |

Most changes need only a new release. A new module, setting or command needs a new tool. Push a release tag after the `releases/<tag>.yaml` file is merged; the workflow checks the file says `release: <tag>`. A release is never marked GitHub's "latest", which stays the newest tool release, where `install.sh` is. `scripts/release-assets.sh <tag>` writes the same two files locally.

## Manifests bundle

A release may carry `manifests: {url, sha256}`: a tar.gz holding the `deploy/k8s/` folder of each public component at the commits the release pins, in the layout of a checkout (`t10-collab/deploy/k8s/...`). With it, a kubernetes config needs no `expose.kubernetes.components`: the bundle is fetched, checked and unpacked into the cache, and the overlay points there. A module whose manifests aren't in it, such as a private add-on's, is an error naming the module, and `components` supplies them from a checkout. The bundle holds public components only.
