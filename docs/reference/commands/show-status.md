---
title: "windsor show status"
description: "Display the readiness of each component."
---

```sh
windsor show status [flags]
```

Print whether each Flux component of the current context is ready, and the reason for each one that is not. The command reads the cluster and changes nothing. It fails when the cluster does not answer in 10 seconds. It does not list Terraform components.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--json` | `false` | Output as JSON instead of a table. |

## Examples

```sh
# List the readiness of each component
windsor show status

# JSON for tooling
windsor show status --json
```

## See also

- [`check`](check.md), [`apply`](apply.md)
- [Blueprint reference](../blueprint.md)
- Source: [cmd/show_status.go](https://github.com/windsorcli/cli/blob/main/cmd/show_status.go)
