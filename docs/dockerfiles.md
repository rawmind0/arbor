# Dockerfiles

Dockerfiles are regular Dockerfiles, built in place from the `dockerfiles`
directory: nothing is generated, so they build with a plain `docker build` too.

## The `BASE` contract

Arbor injects the hierarchy through one build argument, `BASE`:

- a child is built with `--build-arg BASE=<its parent's tag>`
- a root with `base_image` is built with `--build-arg BASE=<base_image>`
- a root without `base_image` gets no `BASE`: its own `FROM` (or an
  `ARG BASE=<default>`) applies

Every Dockerfile that receives `BASE` must:

1. start with `ARG BASE` (comments and parser directives may come first; a
   default such as `ARG BASE=ubuntu:22.04` is allowed), and
2. build its final stage `FROM ${BASE}` (or `$BASE`), directly or through stage
   aliases, so multi-stage builds work:

```dockerfile
ARG BASE
FROM golang:1.23 AS build
RUN go build -o /app .

FROM ${BASE}
COPY --from=build /app /usr/local/bin/app
```

`validate`, `plan` and `build` reject a Dockerfile that breaks these rules,
with one error per image.

The same files build by hand:

```bash
docker build -t acme/base:1.0.2 -f examples/minimal/src/Dockerfile.base examples/minimal/src
docker build -t acme/base_app:1.0.2 --build-arg BASE=acme/base:1.0.2 \
  -f examples/minimal/src/Dockerfile.app examples/minimal/src
```

## Build context and layout

An image's build context is its Dockerfile's folder: `COPY` and `ADD` paths are
relative to it. An image whose Dockerfile is in a subfolder
(`dockerfile: api/Dockerfile`) keeps the files it copies next to it:

```
src/
  Dockerfile.ubuntu       # only instructions (RUN, ENV, ...)
  Dockerfile.golang
  conf/apt.conf           # copied by Dockerfile.ubuntu: COPY conf/apt.conf ...
  api/
    Dockerfile            # COPY go.mod main.go ./
    go.mod
    main.go
```

**Recommended:** keep images that only run instructions as `Dockerfile.<key>`
in the `dockerfiles` directory, and give every image that copies files its own
subfolder. Change detection then works per folder: any change in an image's
folder changes that image only (see
[Changes and versions](changes-and-versions.md)). Keep those subfolders side by
side, not nested.

In a folder shared by several Dockerfiles, a changed file is matched by its
path in the Dockerfile, so a `COPY . .` or a glob there (`COPY conf/*.yaml`)
can't be followed: `validate`, `plan` and `build` warn about it. Give such an
image its own folder.

## Arguments, labels, environment

- Configured `args` are passed as `--build-arg`; the Dockerfile declares
  `ARG NAME` (after `FROM`) to use one, and the same goes for the platform args
  (`TARGETOS`, `TARGETARCH`, ...).
- Configured `labels` (global and the image's) are passed as `--label`. Arbor
  adds the standard OCI ones:

  | Label | Value |
  |---|---|
  | `org.opencontainers.image.title` | the image's name (`ubuntu_golang`) |
  | `org.opencontainers.image.version` | its version |
  | `org.opencontainers.image.base.name` | the image it is built FROM (`BASE`) |
  | `org.opencontainers.image.revision` | the commit it is built from, `-dirty` when a tracked file has uncommitted changes (untracked files don't count; in a git repository) |

- Environment variables are plain `ENV` instructions in the Dockerfile.
