# Changes and versions

One definition of "changed" drives both the version gate (what needs a bump)
and `--changed-only` (what to rebuild). Changes are measured with git, from
`base_ref`.

## What changes an image

- **Its Dockerfile folder.** A changed file belongs to its closest Dockerfile
  folder: its own folder, or the nearest one above it that holds an image's
  Dockerfile. In that folder:
  - a changed Dockerfile changes the images built from it
  - with a single Dockerfile (`src/api/Dockerfile`), any other file in the
    folder, or below it, changes that image
  - with several Dockerfiles (the `Dockerfile.<key>` files in `src/`), another
    file changes only the images whose Dockerfile mentions it: its path
    relative to the folder (`conf/app.yaml`) or a parent folder (`conf/`). A
    file reached only by a glob or `COPY .` isn't detected there (arbor warns,
    see [Dockerfiles](dockerfiles.md))
  - untracked files (not ignored by `.gitignore`) count as changes
- **Its entry** in the config file or `--sources` file, compared with the file
  at the base: `version`, `args`, `labels`, `base_image`, `dockerfile`,
  `architectures`. Comments and formatting don't count. A moved image is a new
  image (its name, and so its tag, changed).
- **The global settings** of the config file: a change changes every image, in
  every file — except the settings that only say how arbor runs (`workers`,
  `task_timeout`, `changed_only`, `skip_version_check`,
  `base_ref`, `version_increment`), which change nothing.
- **A new `--sources` file**: all its images are new.

Children follow their parent: they need a bump and are rebuilt with it.

## What `--changed-only` builds

The changed images and their children — plus the unchanged parents they build
FROM, up to the root. A changed child needs its parent's image
(`BASE=<parent's tag>`), and on a fresh machine that image may be nowhere. So
each such parent is built **only if it is not available**: when the build
runs (after the registry login), arbor checks the parent's tag in the local
image store, then in the registry —

| builder | local | registry |
|---|---|---|
| docker | `docker image inspect <tag>` | `docker buildx imagetools inspect <tag>` |
| podman | `podman manifest exists <tag>` | `podman manifest inspect docker://<tag>` |
| buildah | `buildah manifest inspect <tag>` | `buildah manifest inspect docker://<tag>` |

— and uses it when found; otherwise it builds it (and, with push, pushes it)
before the child. Since the parent is unchanged it keeps its tag, and it is
built only when that tag exists nowhere: nothing published is overwritten.
`plan` marks these images "Only if not available".

## The version gate

An image that changed needs its version bumped, and the bump cascades to its
children. A bump raises the patch (or, with `version_increment: minor`, the
minor) number and keeps the tag's format: `22.04.1` → `22.04.2`, `22.04` →
`22.04.1`, `v1.2.3` → `v1.2.4`, `1.2.3-alpine` → `1.2.4-alpine`; minor:
`22.04.1` → `22.05.0`.

Two changes need no bump, because the image's content stays as it was:

- the image's own `version` (bumping it is the fix)
- where images go: `push` and `registry` (with `--changed-only` they are
  rebuilt, to deliver them there)

An image needs a bump only while its version still equals its version at the
base, so once bumped (in any commit) it is no longer flagged; new images need
none.

```bash
arbor validate          # report the required bumps (and exit 1)
arbor validate --fix    # write them
```

`--fix` writes each bump into the file the image is defined in and changes only
that `version:` value: comments, formatting and everything else stay as they
are. `plan` and `build` run the same check and stop when a bump is missing;
they never rewrite the config. `--skip-version-check` (or
`skip_version_check: true`) bypasses it.

## `base_ref`

`base_ref` (`--base-ref`) is the branch work is merged into:

- default: `master`, else `main`; if neither exists, arbor asks you to set it
- on a feature branch: everything since the branch split from `base_ref`
  (`git merge-base <base_ref> HEAD`) — every commit on the branch plus
  uncommitted changes
- on `base_ref` itself: the uncommitted changes if there are any, otherwise the
  last commit (what a merge brought in). When a push can bring several commits
  (a fast-forward, a direct push), measure from the commit before the push:
  `--base-ref <previous sha>`
- any other ref or commit (`--base-ref HEAD~3`) measures from it
- in CI, checkouts are often shallow and lack the target branch: fetch the
  history (`fetch-depth: 0`) and set `base_ref: origin/<target>`

Arbor runs from any directory of the repository: paths are relative to the
working directory, and `dockerfiles` to the config file.

## Without git

Outside a git repository (or before its first commit) the version gate and
`--changed-only` are disabled, with a warning; everything else works.
