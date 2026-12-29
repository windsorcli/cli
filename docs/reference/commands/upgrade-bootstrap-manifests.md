---
title: "windsor upgrade bootstrap-manifests"
description: "Sync the Talos bootstrap manifests to the cluster."
---

```sh
windsor upgrade bootstrap-manifests [flags]
```

Apply the bootstrap manifests that a Talos control-plane node renders, such as kube-proxy and CoreDNS. Talos does not update these objects after a Kubernetes version change. The command does not prune objects or edit the machine config. The set includes the extra and inline manifests from the machine config. The command skips each live object that a Helm release owns. In other objects, it reverts changes that you or Flux made to the fields that the manifests set. It reads TALOSCONFIG and KUBECONFIG and does not need talosctl.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--node` | `""` | Control-plane node IP address. Required. |
| `--timeout` | `5m0s` | Time limit for the sync and the rollout wait. Set 0 for no limit. |

## Examples

```sh
# After a Kubernetes version change, update kube-proxy and CoreDNS
windsor upgrade bootstrap-manifests --node=10.5.0.10
```

## See also

- [`upgrade cluster`](upgrade-cluster.md)
- [`upgrade node`](upgrade-node.md)
- Source: [cmd/upgrade.go](https://github.com/windsorcli/cli/blob/main/cmd/upgrade.go)
