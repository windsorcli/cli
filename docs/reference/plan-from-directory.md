---
title: "Plan and apply from a directory"
description: "How a program gives Windsor a blueprint in a directory, and how it reads the result of the plan and the apply from a file."
---

This feature is experimental. The files and flags can change in any
release.

With `--from`, `windsor plan kustomize` and `windsor apply kustomize`
read a composed blueprint, its secret values, and a kubeconfig from a
directory. Each command writes its result to the `--outcome` file as
JSON. The Windsor controller runs the commands this way in a cluster.

```bash
windsor plan kustomize --from ./input --outcome ./plan.json
windsor apply kustomize --from ./input --plan ./plan.json --outcome ./outcome.json
```

The commands do not read a project, a context directory, or
`.windsor/`, and they take no stack lock. They need no other tool, such
as `flux` or `git`, on the `PATH`.

| Flag | Command | Meaning |
|---|---|---|
| `--from` | both | The input directory |
| `--outcome` | both | The file for the result. Required with `--from` |
| `--plan` | `apply` | The outcome file of the plan. Required with `--from` |

`--from` does not accept a kustomization name, `--json`, or `--summary`.
The input file sets `prune`.

## Input directory

| File | Contents |
|---|---|
| `input.json` | The context, `prune`, and the blueprint |
| `secrets.json` | The secret values. Leave it out when the blueprint has no secrets |
| `kubeconfig` | The access to the cluster |

```json
{
  "schemaVersion": 1,
  "context": { "name": "prod", "id": "prod8k2" },
  "prune": true,
  "blueprint": {
    "sources": [
      {
        "name": "core",
        "url": "oci://ghcr.io/windsorcli/core:v0.10.0",
        "digest": "sha256:5d0c7a4be1f2936c8d07a5b4c3e2f1908f7e6d5c4b3a29181706f5e4d3c2b1a0"
      }
    ],
    "kustomize": [
      { "name": "ingress", "source": "core", "path": "ingress" }
    ]
  }
}
```

- An `oci://` source MUST have a `digest`.
- Windsor writes the Flux objects to `context.gitopsNamespace`. The
  default is `system-gitops`. The namespace MUST exist.
- `previousSecrets` lists the Secrets that earlier runs wrote, each with
  a `namespace` and a `name`.
- When a source has a `secretName` that is in `secrets.json`, Windsor
  pulls with that login. If it is not there, Windsor reads the Secret
  from the cluster.
- Windsor sends a registry login only over TLS, or to a loopback
  address.

```json
{
  "schemaVersion": 1,
  "salt": "ZXhhbXBsZS1zYWx0LW9mLTMyLWJ5dGVzLW9ubHktMDE=",
  "secrets": [
    {
      "name": "db-admin",
      "kustomization": "system-db",
      "namespaces": ["system-db"],
      "data": { "password": "example-only" }
    }
  ]
}
```

`salt` is 32 random bytes in base64. Windsor uses it as the key of the
hash that replaces each secret value in `inputDigest`. Use the same
input directory for a plan and its apply, because another salt gives
another digest.

`namespaces` lists where Windsor writes a Secret or a ConfigMap. The
default is the one namespace that the Kustomization creates. When two
Kustomizations have a Secret with the same name, each of them MUST have
`namespaces`. This also applies to ConfigMaps.

The files
[`input.schema.json`](https://github.com/windsorcli/cli/blob/main/api/outcome/v1/input.schema.json)
and
[`secrets.schema.json`](https://github.com/windsorcli/cli/blob/main/api/outcome/v1/secrets.schema.json)
list every field.

## Outcome file

Windsor deletes an old outcome file when it starts. It writes the new
file next to the target and then renames it, so a reader never sees half
of a file.

| Field | Meaning |
|---|---|
| `result` | `Succeeded` or `Failed` |
| `error` | The class, message, and object of a failure |
| `clusterChanged` | `true` from the first write request of an apply |
| `inputDigest`, `planDigest` | The digests that the apply compares |
| `sources` | The sources of the blueprint. A URL has no login and no query |
| `changes`, `counts` | The changes, and their number for each action |
| `kustomizations` | The deletes status and the health of each Kustomization |
| `orphans` | The Kustomizations that left the blueprint and stay because `prune` is `false` |

Each GitHub release of the CLI has `outcome.schema.json` as an asset. A
reader MUST ignore a field, an error class, or a `reason` that it does
not know, because Windsor can add one without a new `schemaVersion`.

### Changes

`by: windsor` marks a change to a source, Kustomization, ConfigMap, or
Secret that Windsor writes. `by: flux` marks an object that Flux deletes
because it left the build of its Kustomization. The list has no creates
or changes by Flux.

The action `unknown` means that the plan had no permission to read an
object. If the object is in the blueprint, the apply reads it and then
writes it. If the object is in `previousSecrets`, the apply keeps it.

`recreate: true` marks a delete after which Windsor creates the object
again. Windsor does this for a Secret with a new type and for an
immutable ConfigMap with new data. `cascades: true` marks the delete of
an object, such as a Namespace, that deletes more objects than the list
has.

### Deletes status

| `status` | `reason` | Meaning |
|---|---|---|
| `known` | | The list has each delete |
| `unknown` | `BuildFailed` | The Kustomization does not build |
| `unknown` | `InventoryMissing` | Flux recorded no object list for the Kustomization |
| `notChecked` | `GitSource` | Windsor does not build a Kustomization from Git |

A plan with an `unknown` status still succeeds. A program that approves
plans SHOULD ask a person before it applies one.

Windsor builds a Kustomization only from the files of its artifact. A
kustomization file with a remote reference, such as a Git repository or
a URL, gives `BuildFailed`. A plugin configuration that is a directory
also gives `BuildFailed`.

## How the apply works

The apply compares the input and the cluster with the plan. When they
differ, it stops with the class `PlanDiffers` and writes nothing. It
also stops when it must delete and create a Secret that the plan could
not read.

Then Windsor writes the sources, ConfigMaps, Secrets, and
Kustomizations, and waits until each Kustomization is ready. It deletes
objects after the Kustomizations are ready. When a Kustomization does
not become ready, Windsor deletes nothing that left the blueprint.

Windsor changes and deletes only the Secrets and ConfigMaps that it
created:

- The plan fails with the class `InputInvalid` when the cluster has a
  Secret or ConfigMap of the blueprint that Windsor did not create.
- Windsor deletes a Secret in `previousSecrets` only when its labels name
  Windsor and this context.
- Windsor keeps a Kustomization that left the blueprint when Flux added
  objects to it after the plan, or when Flux deploys it now. The apply
  then also keeps the sources, ConfigMaps, and Secrets that left the
  blueprint, because the Kustomization can use them. Each of these
  deletes has `applied: false` in the outcome.
- When Flux deploys the Kustomization before the plan, the plan does not
  list it. The plan also leaves out the source, ConfigMaps, and Secrets
  that the Kustomization uses.

After a `Stopped` or `ClusterUnavailable` failure with
`clusterChanged: true`, run a new plan before the next apply.

A plan reads each Secret by its name, and needs no permission to list
Secrets. An apply lists Secrets. It also needs permission to read each
object that it writes. Without this permission, it fails with the class
`ClusterForbidden` before its first write. Neither command needs
permission to watch objects.

## Errors and exit codes

The exit code is `0` when `result` is `Succeeded`, and `1` in each other
case. When the exit code is `1` and there is no outcome file, Windsor
stopped before it could write one, for example because of an unknown
flag.

| Class | Command | Retryable | Cause |
|---|---|---|---|
| `InputInvalid` | both | no | The input directory or the plan file is not valid |
| `ClusterUnavailable` | both | yes | The API server does not answer |
| `ClusterForbidden` | both | no | The kubeconfig has no permission |
| `RegistryUnavailable` | `plan` | yes | The registry does not answer |
| `RegistryDenied` | `plan` | no | The registry refuses the login, or its Secret is absent or not valid |
| `SourceNotFound` | `plan` | no | The registry does not have the artifact |
| `PlanDiffers` | `apply` | no | The input or the cluster changed after the plan |
| `WriteRefused` | `apply` | no | The API server refuses a write |
| `NotReady` | `apply` | no | A Kustomization is not ready in time, or a namespace is missing |
| `Stopped` | both | yes | Windsor received `SIGTERM` or `SIGINT` |
| `Internal` | both | no | Windsor has a fault |

## Secret values

Windsor removes each message that contains a value from `secrets.json`,
in plain, base64, JSON, or URL form. For a value with several lines, one
line of 8 characters or more is enough. The text `message removed: it contains a
secret value` replaces the message. This applies to the outcome file and
to each line of the output.

The outcome file has the names of Secrets and of their namespaces.

A credential plugin in the kubeconfig writes its errors directly to the
terminal, and Windsor does not check them.

## Limits

- Windsor deletes only the Secrets in `previousSecrets`. A Secret from
  before the first run of the controller is in no list, so Windsor does
  not delete it.
- Windsor does not list or delete a source or ConfigMap that
  `windsor apply` wrote without `--from` and that left the blueprint.
- An operator can delete objects when its custom resource goes, such as
  the volumes of a database. The plan does not mark these.
- The plan does not report the annotation
  `kustomize.toolkit.fluxcd.io/force` of an object. It reports
  `spec.force` of a Kustomization.
- The list can have an object that Flux keeps, because the object has the
  annotation that disables prune, or because it moved to another
  Kustomization in the same run.
- A `secretGenerator` over a SOPS-encrypted file gives a name with
  another hash in the plan than in the cluster, so the plan can list a
  delete that Flux does not do.
