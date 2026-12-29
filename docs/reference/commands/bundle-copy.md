---
title: "windsor bundle copy"
description: "Copy an air-gapped bundle to a registry"
---

```sh
windsor bundle copy <directory> [flags]
```

Copy the images, charts, and blueprints of an air-gapped bundle to the registries of the context. Images and blueprints go to the registries endpoints, and charts go to charts.registry. With --to, everything goes to one registry, and the command needs no project. Each artifact keeps its digest. Run the command again after a break: it skips what the registry has.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--to` | `""` | Copy everything to this registry, a host with an optional path |

## Examples

```sh
# Fill the registries of the context
windsor bundle copy ./bundle

# Fill one registry from a machine with no project
windsor bundle copy ./bundle --to registry.example.com/windsor
```

## See also

- [`bundle`](bundle.md), [`bundle inspect`](bundle-inspect.md), [`show artifacts`](show-artifacts.md)
- Source: [cmd/bundle_copy.go](https://github.com/windsorcli/cli/blob/main/cmd/bundle_copy.go)
