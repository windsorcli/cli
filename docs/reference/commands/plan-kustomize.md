---
title: "windsor plan kustomize"
description: "Plan Flux kustomization changes."
---

```sh
windsor plan kustomize [component] [flags]
```

Stream 'flux diff' for a specific kustomization, or all kustomizations when no argument is given. Inherits --summary, --json, and --no-color from the parent 'plan' command.

With --from, plan the blueprint in a directory and write the result to the --outcome file. This mode is experimental.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--from` | `""` | Experimental. Read the input from this directory and not from a project. Requires --outcome. |
| `--outcome` | `""` | Experimental. Write the result of a --from run to this file. |

## Examples

```sh
# Stream the diff for one kustomization
windsor plan kustomize dns

# Compact summary across all kustomizations
windsor plan kustomize --summary

# Plan the blueprint in a directory (experimental)
windsor plan kustomize --from ./input --outcome ./plan.json
```

## See also

- [`plan`](plan.md), [`apply kustomize`](apply-kustomize.md), [`destroy kustomize`](destroy-kustomize.md), [Plan and apply from a directory](../plan-from-directory.md)
- Source: [cmd/plan.go](https://github.com/windsorcli/cli/blob/main/cmd/plan.go)
