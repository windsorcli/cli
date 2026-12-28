---
title: "windsor explain"
description: "Trace a blueprint value back to its sources."
---

```sh
windsor explain <path> [flags]
```

Print the value at the given dotted path and the contributions that produced it. Use explain to debug blueprint composition: when a value isn't what you expected, it tells you which facet, source, or expression set it (and which others were overridden).

Path patterns:

    terraform.<component>.inputs.<field>             A terraform input value.
    terraform.<component>.inputs.<field>.components  List of contributions for a list field.
    kustomize.<name>.substitutions.<key>             A Flux substitution.
    kustomize.<name>.components                      List of components in a kustomization.
    configMaps.<name>.<key>                          A blueprint-level ConfigMap entry.
    substitutions.<key>                              A blueprint-level substitution.

For a flux system, <name> is a compiled tier name, such as demo-install or demo-resources-extra.

Status markers in the output:

    (deferred)  value depends on a terraform output not yet available
    (empty)     resolved to an empty string
    (not set)   the referenced facet config was never provided
    (cycle)     the expression chain forms a cycle

A value that the schema marks 'sensitive: true' renders as '<sensitive>', also inside a longer string and in base64.

With --json, the contributions include the overridden ones, and 'reads' holds the references of each effective expression.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--json` | `false` | Output as JSON instead of text. |

## Examples

```sh
# Where does the cluster endpoint come from?
windsor explain terraform.cluster.inputs.cluster_endpoint

# Trace a Flux substitution
windsor explain kustomize.dns.substitutions.external_domain

# Inspect a list field's contributions
windsor explain terraform.cluster.inputs.common_config_patches.components

# Print the trace as JSON
windsor explain terraform.cluster.inputs.cluster_endpoint --json
```

## See also

- [`show`](show.md), [`plan`](plan.md)
- [Facets reference](../facets.md), [Blueprint reference](../blueprint.md)
- Source: [cmd/explain.go](https://github.com/windsorcli/cli/blob/main/cmd/explain.go)
