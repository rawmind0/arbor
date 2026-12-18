# Configuration reference

A config file has two sections: `config` (global settings) and `images` (the
hierarchy). Unknown keys are an error, so a misspelled setting fails the load
instead of being ignored.

## Global settings

```yaml
config:
  builder: docker              # docker, podman or buildah (default: docker)
  architectures:               # default for every image (default: none, the builder's own platform: no --platform)
    - linux/amd64
    - linux/arm64
  dockerfiles: src             # directory holding the Dockerfiles, relative to this file (default: src)
  labels:                      # labels for every image
    project: my-project
  registry:
    url: registry.example.com  # registry host (omit for Docker Hub)
    owner: myorg               # namespace in every image tag (required)
  push: false                  # push every image instead of keeping it local (default: false)
  sbom: false                  # SBOM attestation per image and platform (docker only; default: false)

  # How arbor runs: changing these rebuilds nothing.
  workers: 2                   # builds at a time (default: 2)
  task_timeout: 30m            # time limit for one image's build, all of its steps (default: 30m)
  changed_only: false          # plan/build: only the changed images and their children
  skip_version_check: false    # plan/build: skip the version gate
  base_ref: master             # git ref changes are measured from (default: master, then main)
  version_increment: patch     # what a required bump raises: patch or minor (default: patch)
```

A command-line flag overrides the matching setting (`--push=false` beats
`push: true`).

## Images

```yaml
images:
  ubuntu:                      # a key: lowercase letters, digits, single "-"
    version: 22.04.1
    base_image: ubuntu:22.04   # roots only: the image it is built FROM (passed as BASE)
    dockerfile: Dockerfile.os  # in the dockerfiles directory (default: Dockerfile.<key>);
                               # its folder is the build context
    architectures:             # overrides the global ones; children inherit them
                               # (a child may only narrow its parent's)
      - linux/amd64
    args:                      # --build-arg (the Dockerfile still declares ARG NAME)
      LOCALE: en_US.UTF-8
    labels:                    # --label, on top of the global ones
      layer: os
    images:                    # children: built FROM this image
      golang:
        version: 1.23.6
```

### Names

An image's name is its parent's name, `_`, and its own key: `golang` above is
`ubuntu_golang`; a root's name is its key. Since keys can't contain `_`, a name
maps back to exactly one place in the hierarchy, and two images with the same
key under different parents (`ubuntu_app`, `alpine_app`) are different images.
The name is used in the tag, in `validate` output, and in the
`org.opencontainers.image.title` label; `validate --fix` and change detection
find images by it.

### Tags

```
[<registry.url>/]<registry.owner>/<name>:<version>
```

- `owner: acme` → `acme/ubuntu_golang:1.23.6`
- `url: registry.example.com`, `owner: acme` → `registry.example.com/acme/ubuntu_golang:1.23.6`

### Versions

`major[.minor[.patch]]`, optionally with a `v` prefix and a `-suffix`:
`1.0.1`, `22.04`, `22.04.1`, `v1.2.3`, `1.2.3-alpine`. A version is also the
image tag, so it can't contain `+` and has at most 128 characters; `latest` or
`20.04.x` are rejected. Bumps keep the format (see
[Changes and versions](changes-and-versions.md)).

## Checks when a config loads

Every problem is reported at once, each with its file and image:

- a key that isn't lowercase letters, digits and single `-`
- a missing or invalid version
- `base_image` on a child (a child is built FROM its parent)
- a child architecture its parent isn't built for, or any child architecture
  when its parent has none (it builds for the builder's own platform)
- a repository name over 255 characters
- two images, in any files, with the same tag
- a missing `registry.owner`
- an invalid `task_timeout`, `version_increment` or `builder`
- `sbom` with a builder other than docker

`validate`, `plan` and `build` also check every Dockerfile (see
[Dockerfiles](dockerfiles.md)).

## Several files: `--sources`

```bash
arbor plan --config config.yaml --sources "stacks/*.yaml"
```

Each matching file adds an independent hierarchy (its own queue in the plan),
named after the file (`stacks/databases.yaml` → `databases`). Such a file has an
`images` section only; it uses the main file's global settings. The main config
file is skipped if a pattern matches it. It is an error when:

- a pattern matches no file
- two files have the same name (`a/web.yaml`, `b/web.yaml`), or a file is named
  `main` (the config file's own images)

The same image key may appear in several files; their tags must differ (their
versions, if nothing else).
