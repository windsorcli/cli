---
title: "Windsor state directory"
description: "On-disk layout of the .windsor/ system-managed directory."
---

`.windsor/` lives at the project root. The runtime creates and updates
everything inside it. Operators should not edit these files by hand:
the next command that touches a file regenerates it.

## Layout

```
.windsor/
├── context                                              current context name (single-line text)
├── .build-id                                            per-day build identifier
├── .session.<token>                                     shell-session reset markers
├── cache/oci/<extraction-key>/                          OCI artifact extraction cache
├── cache/oci-original/<extraction-key>/                 the same cache for `bundle` and `push`
├── contexts/<context-name>/
│   ├── workstation.yaml                                 system-managed workstation state
│   ├── partial-run.yaml                                 state of a run that --to stopped
│   ├── terraform/<component-id>/terraform.tfvars        generated Terraform variables
│   ├── .terraform/                                      terraform init working directory
│   └── .tfstate/                                        local-backend state cache
└── plan/<kustomization-name>/kustomization.yaml         ephemeral kustomization (flux diff)
```

## Project-root files

| Path | Type | Description |
|------|------|-------------|
| `context` | text | The current context name, one line. Read by every command that resolves the active context; written by `windsor set context`. |
| `.build-id` | text | Per-day build identifier emitted as `BUILD_ID`. Format: `YYMMDD.<random>.<counter>`. Updated by `windsor build-id --new`. |
| `.session.<token>` | empty marker | Shell-session reset signal. Created when the runtime needs the next hook tick to re-export env; consumed by the shell hook. |
| `cache/oci/<key>/` | directory | Extracted contents of OCI artifacts (blueprints, modules). Persisted across runs; re-extraction is cheap on cache hit. |
| `cache/oci-original/<key>/` | directory | The same contents for `windsor bundle` and `windsor push`, which read only from the original registries. An artifact in `cache/oci/` can come from a mirror in `registries`. |
| `plan/<name>/kustomization.yaml` | YAML | Synthetic kustomization written during `flux diff` for kustomizations that are not yet deployed. Deleted at the end of the diff run. |

## `contexts/<context-name>/`

| Path | Type | Description |
|------|------|-------------|
| `workstation.yaml` | YAML | System-managed workstation state — VM address, runtime driver, DNS address/forwarders, provisioned flags. Distinct from operator-authored `contexts/<name>/values.yaml`. Written by the runtime during `init`/`bootstrap`/`configure`. |
| `partial-run.yaml` | YAML | Terraform components finished by a run that `--to` stopped. `--continue` reads it. A run to the end removes it. |
| `terraform/<component-id>/terraform.tfvars` | HCL | Generated Terraform variables for one blueprint component. All input expressions are evaluated before write. Each command that composes the blueprint, such as `plan`, `apply`, or `up`, rewrites it. |
| `.terraform/` | directory | Terraform's own working directory (provider plugins, module cache). Created by `terraform init`; cleaned by `windsor init --reset`. |
| `.tfstate/` | directory | Local-backend Terraform state cache. Present when `terraform.backend.type=local`; cleaned by `windsor init --reset`. |

## See also

- [Contexts directory reference](contexts.md) — operator-authored `contexts/` layout
- [Configuration reference](configuration.md), [Blueprint reference](blueprint.md)
- [`init`](commands/init.md), [`build-id`](commands/build-id.md), [`set context`](commands/set-context.md)
