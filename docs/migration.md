# Migrating

## To the hierarchical names release

**Image names include their hierarchy.** A child's name is its parent's name,
`_`, and its own key (`app` under `base` is `base_app`), so every child image
gets a new tag (`acme/app:1.0.1` → `acme/base_app:1.0.1`). Update
whatever pulls the images by tag. Keys may only use lowercase letters, digits
and single `-`: rename keys with `_` or uppercase letters.

**`registry.owner` is required.** It no longer defaults to `library` (Docker
Hub's namespace of official images): set the namespace your images belong to,
e.g. `registry: {owner: myorg}`.

**`dockerfiles` is relative to the config file**, not to the working
directory, so a config works from anywhere: `dockerfiles: examples/app/src` in
`examples/app/config.yaml` becomes `dockerfiles: src`.

**Config entries count as changes.** A change to an image's `base_image`,
`args`, `labels` (or the global settings) now needs a version bump, like a
Dockerfile change: it changes what is built under the tag.

**Standard labels.** `image.name`, `image.version` and `image.parent` are
replaced by `org.opencontainers.image.title`, `org.opencontainers.image.version`
and `org.opencontainers.image.base.name` (the image's BASE).

**Stricter configs.** Unknown keys, invalid versions (`+build` metadata
included), `base_image` on a child, a child architecture its parent lacks, a
`--sources` pattern that matches nothing and clashing `--sources` file names
are errors.

**Saved plans** have a new format: regenerate them with `arbor plan --output`.

**On the base branch, pass the commit before the push.** Changes are always
measured from the merge base of `base_ref` and HEAD. On the base branch itself
that is HEAD, so only uncommitted changes count: arbor no longer guesses the
last commit. A CI job that builds pushes to the base branch with
`--changed-only`, or checks their versions, passes the commit before the push:
`--base-ref ${{ github.event.before }}` (GitLab: `$CI_COMMIT_BEFORE_SHA`).

**`config.mode` is not a setting.** Dry runs come from `--dry-run` (and
`--with-errors`) only; a config file with `mode:` fails to load.

**Other defaults.** `task_timeout` defaults to 30m (was 300s). Without
`architectures`, images get no `--platform`: they build for the builder's own
platform, on the machine (or daemon) that runs the build (the macOS release
used to say `darwin/arm64`, the source build `linux/amd64`). A child may only
set `architectures` when its parent has them.

The upgrade changes what every image is built with (new labels, and new tags
for children) without any change in your files, so `validate` can't see it:
bump the versions of the images you publish in the upgrade change. A config
edited for the upgrade (`dockerfiles`, a renamed key) is a change `validate`
sees, and `arbor validate --fix` writes those bumps.

## From Dockerfile templates

Older versions generated Dockerfiles from templates. To migrate:

- `dockerfiles: {source: src, destination: build}` → `dockerfiles: src`; delete
  the generated directory
- in each template, replace the generated `FROM` with `ARG BASE` + `FROM ${BASE}`
  (roots: `ARG BASE=<base_image>`), see [Dockerfiles](dockerfiles.md)
- move each image's `envs:` into `ENV` lines in its Dockerfile
- make `COPY`/`ADD` paths relative to the Dockerfile's folder (the build
  context), not to the directory arbor runs from, and keep those files next to
  the Dockerfile (e.g. `dockerfile: api/Dockerfile`)
- `arbor generate` and `--generate` are gone: `plan` and `build` use the
  Dockerfiles as they are

Configs still using `envs` or the old `dockerfiles` mapping fail to load with a
message saying what to change.
