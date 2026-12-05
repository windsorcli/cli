---
title: "windsor terraform untaint"
description: "Remove the tainted mark from a resource in the state of a component."
---

```sh
windsor terraform untaint <component> <address>
```

Run terraform untaint for one resource, then run terraform plan for the component. The <component> argument must match a terraform component in the blueprint. The <address> argument is the resource address in the component configuration.

## Examples

```sh
# Remove the tainted mark from a virtual machine in the cluster component
windsor terraform untaint cluster module.main.azurerm_linux_virtual_machine.this
```

## See also

- [`terraform import`](terraform-import.md), [`plan terraform`](plan-terraform.md)
- Source: [cmd/terraform.go](https://github.com/windsorcli/cli/blob/main/cmd/terraform.go)
