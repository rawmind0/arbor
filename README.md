# Arbor

Arbor builds a hierarchy of container images — a base OS, the runtimes on top
of it, the apps on top of those — from plain Dockerfiles and one YAML file. It
builds each image as soon as its parent is ready, rebuilds only what changed,
and refuses to build a changed image under its old version.

```
ubuntu ─┬─ ubuntu_nodejs ─┬─ ubuntu_nodejs_frontend
        │                 └─ ubuntu_nodejs_backend
        └─ ubuntu_golang ──── ubuntu_golang_worker
```

## Why arbor

`docker buildx bake` can already build dependent targets. Arbor adds what a
hierarchy of *published, versioned* images needs:

- **A version gate.** An image whose Dockerfile, build context or config entry
  changed needs a version bump, and so do its children; `plan` and `build`
  refuse to run until it has one, and `arbor validate --fix` writes the bumps
  (keeping comments and formatting).
- **Changed-only builds.** `--changed-only` builds the images that changed since
  the base branch, plus their children — and their unchanged parents only when
  they are needed and not available (locally, or in the registry with push).
- **Plain Dockerfiles.** A child builds `FROM ${BASE}`; arbor passes the parent's
  tag as `--build-arg BASE`. The same files build with a plain `docker build`.
- **Docker, Podman or Buildah**, single- or multi-arch, loaded locally or pushed.

## Install

```bash
go install github.com/rawmind0/arbor@latest
```

Release binaries (Linux and macOS, amd64 and arm64) are published for every tag
on [Codeberg](https://codeberg.org/rawmind/arbor/releases).

## Quick start

`examples/minimal/config.yaml` (trimmed) is a base image and an app built on it:

```yaml
config:
  builder: docker              # no architectures: the builder's own platform
  dockerfiles: src            # relative to this file
  registry:
    owner: acme               # every tag starts with it (required)
  labels:
    project: minimal-example

images:
  base:                       # a root: built FROM base_image
    version: 1.0.2
    base_image: alpine:3.18
    images:
      app:                    # a child: built FROM base, named base_app
        version: 1.0.2
```

Each Dockerfile declares `ARG BASE` and builds `FROM ${BASE}`:

```dockerfile
# src/Dockerfile.app
ARG BASE
FROM ${BASE}
ENV APP_ENV=production
CMD ["sh", "-c", "echo app running in ${APP_ENV}"]
```

```bash
arbor validate --config examples/minimal/config.yaml   # config, Dockerfiles, versions
arbor plan     --config examples/minimal/config.yaml   # what would be built, and how
arbor build    --config examples/minimal/config.yaml   # build it
```

`plan` lists each image with its build steps, the child after its parent
(`--format commands` prints them as a shell script):

```
docker buildx build -t acme/base:1.0.2 --load -f examples/minimal/src/Dockerfile.base --build-arg BASE=alpine:3.18 ...
docker buildx build -t acme/base_app:1.0.2 --load -f examples/minimal/src/Dockerfile.app --build-arg BASE=acme/base:1.0.2 ...
```

More in [`examples/`](examples/): a layered hierarchy, multi-arch with push,
Podman, and images split over several files.

## Image names and tags

An image's name is its path in the hierarchy, joined with `_`: `app` under
`base` is `base_app`, `api` under `golang` under `ubuntu` is
`ubuntu_golang_api`. Keys use lowercase letters, digits and single `-`, so a
name always maps back to one image.

The tag is `[<registry.url>/]<registry.owner>/<name>:<version>`. The owner is
required: there is no default, so a tag always says whose image it is.

## Commands

| Command | What it does |
|---|---|
| `arbor validate [--fix]` | Checks the config, every Dockerfile and the versions; `--fix` writes the required bumps. Exits 1 when a bump is missing, so it works as a gate. |
| `arbor plan [--format human\|commands\|graph\|json\|yaml] [--output plan.yaml]` | Shows (or saves) the build plan. |
| `arbor build [--plan plan.yaml] [--workers N]` | Builds the images: up to `workers` at a time, each as soon as its parent is built. A failure stops only that image's children. A saved plan runs as generated; only `--workers` and `--task-timeout` apply to it. |
| `arbor version` | The arbor version. |

`plan` and `build` share: `--changed-only`, `--base-ref <ref>`,
`--sources <glob>` (more image files), `--push`, `--sbom`,
`--skip-version-check`, `--task-timeout`, `--dry-run` (print the commands
instead of running them; `--with-errors` simulates failures). `plan
--git-status` also shows the repository state. Every command takes `--config`
and `--log-level`.

## Running in CI

```bash
# A pull request: the version gate, then the changed images only.
arbor validate --config config.yaml
arbor build --config config.yaml --changed-only

# The default branch after a push: build and push what the push brought in,
# measured from the commit before it.
REGISTRY_USERNAME=... REGISTRY_PASSWORD=... \
  arbor build --config config.yaml --changed-only --push --base-ref "$BEFORE_SHA"
```

Changes are everything since the merge base of `base_ref` and HEAD, committed
or not. On the base branch itself that is HEAD (only uncommitted changes), so
there pass the commit before the push: `${{ github.event.before }}` on GitHub
Actions, `$CI_COMMIT_BEFORE_SHA` on GitLab. It covers every pushed commit,
however they were merged. On a branch's first push that value is all zeros:
build everything instead (no `--changed-only`).

Check out the full history (e.g. `fetch-depth: 0`) and, when the target branch
isn't checked out locally, set `base_ref: origin/<branch>`. Without
`REGISTRY_USERNAME`, arbor uses the registry credentials already configured (a
login step, a credential helper).

## Documentation

- [Configuration reference](docs/configuration.md) — every setting, image names, tags and the checks a config must pass
- [Dockerfiles](docs/dockerfiles.md) — the `BASE` contract, build contexts, labels
- [Changes and versions](docs/changes-and-versions.md) — what counts as a change, the version gate, `base_ref`
- [Building](docs/building.md) — scheduling, builders, push, SBOM, saved plans
- [Migrating](docs/migration.md) — upgrading from an earlier arbor

## Development

Requires Go 1.27+, and Docker (with buildx), Podman or Buildah to build the
examples for real.

```bash
make ci                 # every check: fmt-check, tidy-check, vet, lint, test, the examples
make test               # every test, with the race detector (TESTFLAGS=-v for verbose)
make build              # binary for this platform (goreleaser)
make example-plan EXAMPLE=hierarchy
make example-build EXAMPLE=multiarch DRY=1
```

Releases are built by goreleaser from tags (`make release`).

## License

MIT — see [LICENSE](LICENSE).
