# Building

## How a build runs

`arbor build` runs up to `workers` builds at a time. An image starts as soon as
its parent has been built — it doesn't wait for unrelated images. When an
image fails, only its descendants are skipped; every other image still builds.

The output of every build is streamed as it runs, each line prefixed with the
image's name (`[ubuntu_golang] #5 RUN ...`). The summary lists every image:
built, already available or not needed (unchanged parents of a
`--changed-only` build, see [Changes and versions](changes-and-versions.md)),
failed (with its last output lines), or not built and why.

- `task_timeout` (default 30m) limits one image's build, all of its steps.
- Ctrl-C or SIGTERM (a cancelled CI job) while the plan runs (the registry
  login is its first task, then the builds) stops what is running, with
  everything it started, and reports what wasn't built. A stopped build (or
  one past `task_timeout`) gets SIGTERM, so buildah/podman can clean up, and
  SIGKILL if it is still running 10s later. A second Ctrl-C (or SIGTERM)
  kills everything running at once and exits arbor (status 130). Before the
  plan runs (while it is being made) nothing is running: Ctrl-C just exits.
- A build step that exits while a process it started still holds its output
  (a background helper) ends 2s later, with the output read so far; that
  process is left running, as builders may leave one on purpose.
- `--dry-run` prints each command instead of running it; with `--with-errors`
  the build of about half the images fails (always the same ones).

## How each image is built

Every image, single- or multi-arch, is built for all of its architectures at
once. Without push it stays in the local image store, where its children find
it; with push it goes to the registry before its children build.

| builder | without push | with push |
|---|---|---|
| docker | `docker buildx build --platform … -t <tag> --load` | `docker buildx build --platform … -t <tag> --push` |
| podman / buildah | `<builder> manifest rm <tag>` (a failure is fine: there may be none), then `<builder> build --platform … --manifest <tag>` | the same, then `<builder> manifest push --all <tag> docker://<tag>` |

- docker without push: children resolve `FROM` from the local image store, so
  use the default `docker` buildx driver (a `docker-container` builder doesn't
  read it). Loading a multi-arch image or an SBOM needs the containerd image
  store (the default since Docker 29): `build` checks it before starting.
- podman / buildah keep each image in a local manifest list named after its
  tag; the old list is dropped first, since a rebuild would otherwise add a
  second image per platform. A multi-arch build gets `--jobs <platforms>` so
  the platforms build in parallel.

## Registry login and push

Once the plan is checked, every build starts with a login to `registry.url`
(Docker Hub when unset; 2 minutes at most), push or not: a build may pull a parent from the registry, e.g. one that
`--changed-only` doesn't rebuild. It uses `REGISTRY_USERNAME` /
`REGISTRY_PASSWORD` (the password through stdin); without `REGISTRY_USERNAME`
it logs in nothing and uses the credentials already configured (a previous
`docker login`, a credential helper, a CI login step).

`push: true` (or `--push`) pushes every image to `registry.url` under
`registry.owner`.

## SBOM attestations

`sbom: true` (or `--sbom`, docker only) adds `--sbom=true` to every build:
BuildKit scans each platform's image and attaches the SBOM to it, pushed with
the image. Read it with
`docker buildx imagetools inspect <tag> --format '{{json .SBOM}}'`.

## Plans

`arbor plan` shows what `build` would do; `--output` saves it and
`arbor build --plan` runs it later, as it was generated:

```bash
arbor plan --output build-plan.yaml       # YAML; .json for JSON
arbor plan --format graph | dot -Tsvg     # the dependency graph (Graphviz)
arbor plan --format commands > build.sh   # the commands as a shell script, in order
arbor build --plan build-plan.yaml --workers 4
```

With `--plan`, only `--workers` and `--task-timeout` apply; the flags that
shape a plan (`--push`, `--changed-only`, `--config`, ...) are refused. A saved
plan holds the commands it runs (it is a script), and its format version:
regenerate a plan saved by another arbor version.

In a git repository a plan's paths (Dockerfiles, build contexts) are relative
to the repository root, and its commands run there: the same config gives the
same plan from any directory, and `build --plan` works from any directory of
the repository (the `commands` script starts with a `cd` to the root).
Outside git they are relative to the directory the plan was made in.
