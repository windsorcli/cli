---
title: "windsor apply kustomize"
description: "Apply Flux kustomization(s) to the cluster."
---

```sh
windsor apply kustomize [name] [flags]
```

Apply a single Flux kustomization to the cluster by name, or all kustomizations when no argument is given.

Waits until the applied kustomizations are Ready, and fails when one does not become Ready.

With --from, apply the blueprint in a directory when the plan in the --plan file still agrees with the cluster. This mode is experimental.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--from` | `""` | Experimental. Read the input from this directory and not from a project. Requires --outcome. |
| `--outcome` | `""` | Experimental. Write the result of a --from run to this file. |
| `--plan` | `""` | Experimental. Apply only the changes in this outcome file of 'windsor plan kustomize --from'. |

## Examples

```sh
# Apply all kustomizations
windsor apply kustomize

# Apply just the dns kustomization
windsor apply kustomize dns

# Same, using the 'k8s' alias
windsor apply k8s dns

# Apply the blueprint in a directory (experimental)
windsor apply kustomize --from ./input --plan ./plan.json --outcome ./outcome.json
```

## See also

- [`apply`](apply.md), [`plan kustomize`](plan-kustomize.md), [`destroy kustomize`](destroy-kustomize.md), [Plan and apply from a directory](../plan-from-directory.md)
- Source: [cmd/apply.go](https://github.com/windsorcli/cli/blob/main/cmd/apply.go)
