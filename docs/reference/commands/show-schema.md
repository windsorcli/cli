---
title: "windsor show schema"
description: "Show the configuration keys you can set."
---

```sh
windsor show schema [path] [flags]
```

Show the configuration keys under a path. With no path, show the top level.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--json` | `false` | Output as JSON. |

## Examples

```sh
# Top level keys
windsor show schema

# Keys under one path
windsor show schema cluster.workers

# JSON output
windsor show schema cluster --json
```

## See also

- [`show values`](show-values.md), [`explain`](explain.md)
- [Configuration reference](../configuration.md)
- Source: [cmd/show_schema.go](https://github.com/windsorcli/cli/blob/main/cmd/show_schema.go)
