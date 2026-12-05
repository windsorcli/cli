---
title: "windsor terraform"
description: "Run Terraform state commands for one component."
---

```sh
windsor terraform
```

Run a Terraform state command for one terraform component of the blueprint. Windsor sets up the backend, TF_DATA_DIR, variables, and var files as windsor apply does.

## Subcommands

- [`windsor terraform import`](terraform-import.md) — Import an existing resource into the state of a component.
- [`windsor terraform untaint`](terraform-untaint.md) — Remove the tainted mark from a resource in the state of a component.

## See also

- [`apply terraform`](apply-terraform.md), [`plan terraform`](plan-terraform.md)
- Source: [cmd/terraform.go](https://github.com/windsorcli/cli/blob/main/cmd/terraform.go)
