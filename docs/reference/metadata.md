---
title: "Metadata"
description: "Optional metadata.yaml file that ships alongside a blueprint at contexts/_template/metadata.yaml."
---

Optional metadata.yaml file that ships alongside a blueprint at
contexts/_template/metadata.yaml. 'windsor bundle' and 'windsor push' use it
to derive the artifact name and tag. The CLI also uses it to validate version
compatibility before loading the blueprint.

## Fields

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Blueprint name. Required for bundling and pushing. **(required)** |
| `author` | `string` | Author or maintainer of the blueprint. |
| `changelogUrl` | `string` | URL to the blueprint's changelog or release notes. 'windsor upgrade' prints it for each source that moves to a version that sets it. |
| `cliVersion` | `string` | Semver constraint for the required CLI version. When set, the CLI validates that its current version satisfies this constraint before loading the blueprint. Examples: '>=0.9.0', '~0.9.0', '>=0.9.0 <0.10.0'. If the constraint is not satisfied, blueprint loading fails with an explanatory error. |
| `description` | `string` | One-line description of the blueprint. |
| `homepage` | `string` | URL to the blueprint's homepage or documentation. |
| `license` | `string` | SPDX license identifier or expression (e.g., MIT, Apache-2.0). 'windsor bundle' and 'windsor push' write it to the BOM. |
| `tags` | `array<string>` | Tags for categorizing or organizing the blueprint. |
| `version` | `string` | Blueprint version. Used for artifact tagging when pushing to registries; serves as the default tag when --tag is omitted on 'windsor bundle' / 'windsor push'. |

## Examples

```yaml
name: my-blueprint
version: 1.0.0
description: A sample blueprint
author: John Doe
tags:
  - infrastructure
  - kubernetes
homepage: https://example.com/my-blueprint
changelogUrl: https://example.com/my-blueprint/releases
license: MIT
cliVersion: ">=0.9.0"
```

## See also

- [`windsor bundle`](commands/bundle.md), [`windsor push`](commands/push.md)
- [Sharing blueprints](https://www.windsorcli.dev/blueprints/sharing)
- Source schema: [pkg/runtime/config/schemas/artifacts/metadata.yaml](https://github.com/windsorcli/cli/blob/main/pkg/runtime/config/schemas/artifacts/metadata.yaml)
