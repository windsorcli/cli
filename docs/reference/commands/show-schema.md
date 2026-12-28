---
title: "windsor show schema"
description: "Display the keys that the schema accepts."
---

```sh
windsor show schema [path] [flags]
```

Print the configuration keys that the schema of the loaded blueprint accepts. With no path, print one level. With a dotted path, print that key and all of its descendants. In a map with free keys, any name is a valid path segment. The entries of a list need no segment of their own. Defaults to YAML; use --json for JSON.

The output does not show the default of a key marked 'sensitive: true'.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--json` | `false` | Output as JSON instead of YAML. |

## Examples

```sh
# List the top level keys
windsor show schema

# Show the keys under one path
windsor show schema cluster.workers

# JSON for tooling
windsor show schema cluster --json
```

## See also

- [`show values`](show-values.md), [`explain`](explain.md)
- [Configuration reference](../configuration.md)
- Source: [cmd/show_schema.go](https://github.com/windsorcli/cli/blob/main/cmd/show_schema.go)
