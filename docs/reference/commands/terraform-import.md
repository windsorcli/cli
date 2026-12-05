---
title: "windsor terraform import"
description: "Import an existing resource into the state of a component."
---

```sh
windsor terraform import <component> <address> <id>
```

Run terraform import for one resource, then run terraform plan for the component. The <component> argument must match a terraform component in the blueprint. The <address> argument is the resource address in the component configuration. The <id> argument is the ID that the provider expects for the resource.

Do not copy the ID from terraform error text without a check. Error text can show the ID in a different format, for example a GUID without its dashes.

## Examples

```sh
# Import an existing resource group into the network component
windsor terraform import network module.main.azurerm_resource_group.this /subscriptions/<subscription>/resourceGroups/example

# Same, using the 'tf' alias
windsor tf import network module.main.azurerm_resource_group.this /subscriptions/<subscription>/resourceGroups/example
```

## See also

- [`terraform untaint`](terraform-untaint.md), [`plan terraform`](plan-terraform.md)
- Source: [cmd/terraform.go](https://github.com/windsorcli/cli/blob/main/cmd/terraform.go)
