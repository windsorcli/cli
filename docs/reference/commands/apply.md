---
title: "windsor apply"
description: "Apply terraform and install the blueprint."
---

```sh
windsor apply [flags]
```

Run Terraform components, then install the Flux blueprint. Use the 'terraform' or 'kustomize' subcommand to scope to a single layer.

For workstation contexts, prefer 'windsor up' — it does the same work plus VM management.

Waits until every kustomization is Ready. Apply fails when a kustomization fails: a BuildFailed or ArtifactFailed condition, or a failed HelmRelease. Apply also fails when a kustomization is still in progress at the end of the wait. If the blueprint declares post-run notes and --prune is not set, apply gives a warning for a kustomization in progress, and does not fail.

When 'windsor plan' saved a record of its changes, apply plans again first. When the two plans are different, apply stops before it changes anything, on a terminal and in CI. When apply stops, run 'windsor plan' again, read the new changes, then run apply. Each apply uses the record one time, and on a terminal a record is valid for one hour. When there is no valid record, apply does not compare plans and does not ask for confirmation.

Pass --prune to also remove kustomizations the blueprint disables or no longer declares, once the new set is Ready.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--prune` | `false` | Remove kustomizations the blueprint disables or no longer declares. |

## Subcommands

- [`windsor apply kustomize`](apply-kustomize.md) — Apply Flux kustomization(s) to the cluster.
- [`windsor apply terraform`](apply-terraform.md) — Apply Terraform changes for a single component.

## Examples

```sh
# Apply everything
windsor apply

# Apply and remove kustomizations that are disabled or no longer declared
windsor apply --prune

# Apply only the cluster terraform component
windsor apply terraform cluster

# Apply just the dns kustomization
windsor apply kustomize dns
```

## See also

- [`plan`](plan.md), [`destroy`](destroy.md), [`up`](up.md), [`bootstrap`](bootstrap.md)
- Source: [cmd/apply.go](https://github.com/windsorcli/cli/blob/main/cmd/apply.go)
