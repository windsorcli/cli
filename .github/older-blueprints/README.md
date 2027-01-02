# Older blueprints

The CI job `Older blueprints` checks that the CLI in a pull request works with older `core`
releases. It needs no cluster, cloud login, or secret. Run it locally with `task test:blueprints`.
`gh`, `jq`, and `kustomize` must be on your `PATH`.

The check does these steps for the newest patch of each of the last two `core` minors, and for each
platform that has a `platform-*.yaml` facet in that release:

1. Composes the blueprint with the CLI from the checkout.
2. Builds each Flux Kustomization with `kustomize`, with the components in the composed order.
3. Composes the same files with the newest released CLI.
4. Compares the manifests and the substitution values of the two CLIs. It ignores a substitution
   value that is empty, because Flux substitutes the same for an empty value and a missing one.

## When the check fails

A failure names the `core` version, the platforms, the Kustomization, and the error. A difference
from the released CLI can be a fault, even when every build passes. A patch that runs before its
target exists can disappear with no error.

If the difference is intended, add a line to `accepted-differences.txt` with its reason.

## Values files

`values/<platform>.yaml` and `values/_common.yaml` together make the `values.yaml` of one context.
They turn on the add-ons so that the check builds as many components as possible. A file in
`values/v0.8/` replaces the file with the same name for `core` v0.8. Add a folder like it when the
schema of a new minor changes.

## Options

Set these environment variables to change what a local run checks:

| Variable | Meaning |
| --- | --- |
| `CORE_VERSIONS` | The `core` tags, such as `v0.9.2 v0.8.0`. |
| `REF_VERSION` | The CLI tag that makes the reference manifests. |
| `PLATFORMS` | The platforms, such as `metal aws`. |
| `JOBS` | The number of parallel workers. |
| `KEEP_WORK` | Set to keep the work directory with the composed files and the diffs. |
