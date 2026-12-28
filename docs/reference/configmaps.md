---
title: "ConfigMaps"
description: "How a flux system declares ConfigMaps from data keys and files, and how Windsor applies, prunes, and rolls them."
---

A flux system can declare Kubernetes ConfigMaps under `configMaps:`.
Each entry gets its keys from `data`, from files that `files` patterns
match, or from both. Windsor applies each ConfigMap before the owning
kustomization, on each run that applies the blueprint.

```yaml
flux:
  - name: home-assistant
    configMaps:
      automations-python:
        data:
          settings.json: ${jsonString(home_assistant.automations.settings)}
        files:
          - ./files/automations/*.py
          - ${home_assistant.automations.path ?? 'automations'}/*.py
```

The [Blueprint reference](blueprint.md) lists the
fields. Facets merge `configMaps:` entries by name, as they merge
`secrets:` entries. Only a facet can set `files` and `input`. Windsor
stops with an error when a flux system in a `blueprint.yaml` sets them.

## Namespaces

With no `namespaces`, the ConfigMap goes to the one namespace that the
owning kustomization creates. Each named namespace MUST be one that the
kustomization creates. A ConfigMap whose namespace does not exist yet
waits for it, as a Secret does.

## Pattern roots

The form of a `files` pattern sets the folder that Windsor matches it
in. Windsor does not fall back from one root to the other.

| Pattern form | Root | Files |
|---|---|---|
| Starts with `./` or `../` | The template root, from the folder of the facet file | Blueprint files. They ship in the blueprint artifact. |
| Any other relative pattern | The project root | User files. They stay in the user's project. |

For a blueprint from an OCI registry, Windsor matches a `./` pattern
against the files of the artifact. A project-root pattern always reads
the project that runs `windsor`.

Each pattern is an expression. Windsor evaluates it and then expands
the glob on each run. The key of a file is its base name.

## Defaults and overrides

A later pattern replaces the keys of an earlier pattern. A blueprint
uses this to ship default files that a user replaces one file at a
time. In the example above, a user file `automations/lights.py`
replaces the blueprint file `files/automations/lights.py`.

Windsor stops with an error in these cases:

- Two matches of one pattern give the same key.
- A file key is also a `data` key.

To let the user choose the source folder, put the pattern in an
expression with a default, for example
`${zigbee2mqtt.config.files ?? './files/zigbee2mqtt/*.yaml'}`.

## Templating

Windsor copies each file as it is, so a file can hold `${` for its own
use. To give values to a runtime, add a `data` key, for example
`settings.json: ${jsonString(...)}`. The runtime reads that key next
to the files.

When an entry sets `input`, Windsor templates each blueprint file of
the entry as `yamlString(path, input)` does. A file reads its values as
`${input.<name>}`. Windsor never templates a project-root file, also
when the entry sets `input`.

## Rules for files

Windsor checks each pattern before it applies anything:

- A pattern MUST be relative.
- A pattern MUST NOT contain `**`. Each key is a file name, with no
  subfolders.
- A project-root pattern MUST NOT contain a `..` segment or a segment
  that starts with `.`. It MUST NOT start under `contexts/`, in any
  letter case.
- A blueprint pattern MUST stay inside the template root.

Windsor checks each match:

- Windsor skips a file whose name starts with `.`, and a file under
  `contexts/` or a dot folder.
- A symlink that resolves outside its root is an error. A symlink to a
  file that does not exist is also an error.
- A symlink that resolves into a credential directory, such as `.kube/`,
  is an error in any context. See the
  [list of credential directories](contexts.md#context-name).
- A match that is a context secret file, such as
  `infra/contexts/<name>/secrets.yaml`, is an error. A symlink that
  resolves to one is also an error. See the
  [list of secret files](contexts.md#context-name).
- Each match MUST be a regular file of 1 MiB or less.
- Each file MUST be valid UTF-8 text.
- Each key MUST match `[-._a-zA-Z0-9]+`. Windsor does not rename a
  file.
- The data of one ConfigMap MUST NOT be larger than 1 MiB. The error
  names the largest keys with their sizes.

A pattern with no match gives no keys. An entry with no keys gives an
empty ConfigMap, so a workload that mounts it still starts.

A ConfigMap is plaintext. Do not put a credential in a folder that a
`files` pattern reads, because the file is also plaintext in git. Use
a `secrets:` entry with a `secret()` value instead.

## Apply, prune, and roll

On each run that applies the blueprint, Windsor:

1. Applies each ConfigMap with server-side apply. The ConfigMap gets
   the context labels and `windsorcli.dev/configmap-owner=<kustomization>`.
   Windsor stops with an error when a ConfigMap of that name exists
   without the owner label, and does not change it.
2. Deletes each ConfigMap of the context that the blueprint no longer
   declares. Windsor never deletes a ConfigMap without the owner label.
3. Sets `configmap.checksum.windsorcli.dev/<name>` on the pod template
   of each Deployment, StatefulSet, and DaemonSet in the namespace that
   reads the ConfigMap. A data change thus restarts those workloads.

A workload reads a ConfigMap through a `configMap` volume,
`envFrom.configMapRef`, or `env.valueFrom.configMapKeyRef`. A runtime
that reloads its files can mount the ConfigMap as a folder with no
`subPath` and set `windsorcli.dev/configmap-roll: "false"` on the
workload. Windsor then does not restart it.

## Top-level configMaps

A blueprint can also declare `configMaps:` at the top level. Every
kustomization reads these ConfigMaps for PostBuild substitution.

| Level | Namespace | Substitution | `files`, `input`, `namespaces` |
|---|---|---|---|
| Top level | the gitops namespace | Yes | Not allowed |
| Flux system | the kustomization namespace, or `namespaces` | No | Allowed |

A top-level entry puts its keys under `data`:

```yaml
configMaps:
  settings:
    data:
      DOMAIN: example.com
```

Windsor still reads the flat form, where the entry itself is a map of
strings, and shows a deprecation warning. An entry with a map or list
value reads as the new form, so a flat key named `files` never becomes
a file source.

## Bundles

`windsor bundle` puts `contexts/_template` into the artifact. It does
not put project-root folders into the artifact. In a blueprint
repository, a project-root pattern can match the designer's own files,
which then do not ship. `windsor bundle` warns about each such pattern
and names the files. To ship them, move the files under
`contexts/_template` and start the pattern with `./`.

## See also

- [Blueprint reference](blueprint.md) — the `configMaps` and `secrets` fields
- [Facets reference](facets.md) — how facets contribute flux systems
- [`bundle`](commands/bundle.md) — the bundle warnings
