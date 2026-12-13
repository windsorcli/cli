---
title: "Facets"
description: "Conditional blueprint fragments that compose into a base blueprint."
---

Conditional blueprint fragments that compose into a base blueprint. A facet
declares terraform components, kustomizations, configuration blocks, and
substitutions. Windsor merges these into the blueprint only when the
facet's 'when' expression evaluates to true against the operator's
configuration. Facets live under contexts/_template/facets/ as one .yaml
file per facet, and compose in ordinal order (lower-priority first) within
a single blueprint. Across blueprints, a source composes before the
blueprint that references it; see the Composition order reference.

## Fields

| Field | Type | Description |
|------|------|-------------|
| `kind` | `string` | Resource kind, following Kubernetes conventions. Must be 'Facet'. **(required)** |
| `apiVersion` | `string` | API schema version. Must be 'blueprints.windsorcli.dev/v1alpha1'. **(required)** |
| `metadata` | `object` | Identity for the facet. **(required)** |
| `backend` | `string` | Contributes to Blueprint.backend (the terraform component that terminates the backend's component chain). The composer merges this across active facets by ordinal precedence; the highest-ordinal non-empty value wins. |
| `config` | `array<object>` | Named configuration blocks exposed at scope root. Terraform inputs and kustomize substitutions reference '<name>' (scalar/list values) or '<name>.<key>' (map values), e.g. 'talos.controlplanes'. A block is private to the blueprint whose facets define it, unless the schema declares its name or the blueprint lists it under exports:. Facets of other blueprints can read and write a schema value. They can read an exported block but not write it. They cannot read or write a private block. |
| `crds` | `array<string>` | References into the vendored CRD catalog, version-pinned (e.g. 'cert-manager-1.16.2'). The composer collects these across all enabled facets and dedups them; a facet's CRDs install from the source that carries it — the blueprint's own (default/project) crds: list, or that source's crds when it comes from an install:true OCI source. The provisioner installs each ahead of the kustomize layer, so every kustomization sees its CRDs Established without a facet author naming a CRD in dependsOn. Entries may use '${...}' expressions that resolve against the facet scope and prune to empty — e.g. "${gateway.driver == 'envoy' ? 'envoy-gateway-1.7.1' : ''}" — so one facet can select different CRDs per driver. Each resolved reference must be a single path segment; values containing '/', '\', or '..' are rejected at composition time because they would escape the crds/ catalog directory. |
| `flux` | `array<object>` | System entries contributed by this facet — functional layers that each compile to an install Kustomization plus resources-variant Kustomizations. Distinct from 'kustomize:' (1:1 passthrough). See the flux: shape in the [Blueprint reference](blueprint.md): name (required), path, source, enabled, destroy, when, dependsOn, strategy, ordinal, install, resources, secrets, configMaps. 'secrets' maps <secret-name> to a data map of <key>: <value>, where each value is an expression resolved at apply time — a ${...} reference to any config property, a secret() call, or an env("NAME") lookup (nil when unset, so it composes with ??, e.g. `${hetzner.token ?? env("HETZNER_TOKEN")}`) — not a plaintext literal. Each entry is materialized as a Kubernetes Secret with those data keys in the system's namespace, typed Opaque by default. Two data-key conventions synthesize a kubernetes.io/dockerconfigjson Secret instead, for use as an imagePullSecret: a '.dockerconfigjson' key is materialized as-is, or 'docker-username' plus 'docker-password' (with an optional 'docker-server', defaulting to 'ghcr.io') are combined into a '.dockerconfigjson' entry and dropped from the Secret's data. A 'type: kubernetes.io/tls' entry sets the Secret type explicitly and needs the 'tls.crt' and 'tls.key' data keys. A facet may write 'secrets' as one ${...} expression instead of a map, to declare Secrets whose names and count come from values, such as a list. The expression MUST evaluate to a map of <secret-name> to {data, namespaces, type}, or to nil for no Secrets. Each data value is a reference body without the ${} wrapper, such as 'automation.routines.daily.token', and Windsor wraps it in ${...}. A nil data value drops its key. For example: `secrets: ${fromPairs(map(filter(keys(routines ?? {}), routines[#].token != nil), ['job-' + #, {data: {token: 'routines.' + # + '.token'}}]))}`. |
| `kustomize` | `array<object>` | Kustomizations contributed by this facet. Each entry extends the blueprint's Kustomization fields with conditional fields (when, strategy, ordinal, requires). Deprecated alias of 'flux:'; both keys are accepted and merge into the same list. |
| `messages` | `array<object>` | Operator-facing notes rendered at the end of a bootstrap/apply run. Unlike a requires: message (failure path, pre-flight, verbatim), a post-run message is on the success path, rendered after apply, and interpolated against composed scope — so its text can carry run values (e.g. terraform_output). |
| `ordinal` | `integer` | Merge precedence relative to other facets in the same blueprint. Higher ordinal wins on conflict (processed later). Default by file-name prefix: 'config-*' 100, 'provider-*'/'platform-*' with '-base' 199, other 'provider-*'/'platform-*' 200, 'option-*'/'options-*' 300, 'addon-*'/'addons-*'/'app-*'/'apps-*' 400, otherwise 0. Ordinal does not cross a source boundary: a blueprint's facets always compose after the facets of the sources it references, whatever ordinal either side sets. |
| `requires` | `array<object>` | Input-requirement blocks for the facet as a whole. When the facet is active and a block's optional 'when' holds, every path in that block must resolve to a present, non-empty value in the merged scope. A block without paths rejects a combination of values: it fails when its 'when' holds. Windsor aggregates the unmet blocks across every active facet into one user-facing error. |
| `substitutions` | `map<string>` | Top-level key/value pairs evaluated with facet scope and injected into 'values-common', making them available to every kustomization via PostBuild substitution. Values may use expression syntax (e.g. '${dns.domain}') resolved against active facet config blocks. |
| `terraform` | `array<object>` | Terraform components contributed by this facet. Each entry extends the blueprint's TerraformComponent fields with conditional fields (when, strategy, ordinal, requires). |
| `when` | `string` | Expression that gates the facet. Evaluated against merged configuration values; the facet is applied only when the expression yields true. Examples: "platform == 'aws'", "observability.enabled == true && observability.backend == 'quickwit'". Empty 'when' means the facet always applies. |

## metadata

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Facet's unique identifier within the template. **(required)** |
| `description` | `string` | One-line overview of what the facet contributes. |

## config[]

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Block identifier; exposed at scope root. **(required)** |
| `value` | `any` | The block's content. May be a scalar, list, or map. References from terraform.inputs and kustomize.substitutions use the block name for scalar/list, or '<name>.<key>' when value is a map. **(required)** |
| `ordinal` | `integer` | Per-block override of the facet's ordinal for merge precedence. Higher wins on conflict. When unset, the parent facet's ordinal is used. |
| `requires` | `array<object>` | Requirement blocks scoped to this config block. Evaluated only when the parent facet is active AND this block's 'when' holds; missing paths surface under the effective AND condition. |
| `strategy` | `string` | How this block merges with same-named blocks from other facets. 'merge' (default) deep-merges; 'replace' overwrites; 'remove' deletes the block from scope. One of: `merge`, `replace`, `remove`. |
| `when` | `string` | Optional expression that gates this block. Empty means the block is always evaluated when the parent facet is active. |

### config[].requires[]

| Field | Type | Description |
|------|------|-------------|
| `message` | `string` | Author-supplied context for the aggregated error. Shown under each missing path, or as the conflict text on a block without paths. Required on a block without paths. |
| `paths` | `array<string>` | Dotted scope keys whose values must be present and non-empty. Omit to make the block reject the combination that 'when' describes. |
| `when` | `string` | Expression gating this requirement. Empty means the block applies whenever the parent (facet, config block, or component) is active. Required on a block without paths. |

## kustomize[]

| Field | Type | Description |
|------|------|-------------|
| `ordinal` | `integer` | Per-kustomization override of the facet's ordinal for merge precedence. |
| `requires` | `array<object>` | Requirement blocks scoped to this kustomization. Evaluated only when the parent facet is active and this kustomization's 'when' holds. |
| `strategy` | `string` | How this kustomization is merged into the blueprint. 'merge' (default) deep-merges with existing kustomizations matching the same Name; 'replace' overwrites; 'remove' deletes only the named non-index fields from the matching kustomization. It never deletes the whole kustomization. A merge with a higher ordinal can add a removed field back. See [Composition order](composition-order.md#removals). One of: `merge`, `replace`, `remove`. |
| `when` | `string` | Expression that gates this kustomization. Empty means the kustomization is always applied when the parent facet matches. |

### kustomize[].requires[]

| Field | Type | Description |
|------|------|-------------|
| `message` | `string` | Author-supplied context for the aggregated error. Shown under each missing path, or as the conflict text on a block without paths. Required on a block without paths. |
| `paths` | `array<string>` | Dotted scope keys whose values must be present and non-empty. Omit to make the block reject the combination that 'when' describes. |
| `when` | `string` | Expression gating this requirement. Empty means the block applies whenever the parent (facet, config block, or component) is active. Required on a block without paths. |

## messages[]

| Field | Type | Description |
|------|------|-------------|
| `text` | `string` | The message body. Expression-evaluated against composed scope, so it may reference config values and run outputs (e.g. "${terraform_output('dns-zone', 'nameservers')}"). **(required)** |
| `when` | `string` | Optional expression gating whether this message renders. Empty means always. Evaluated against composed scope. |

## requires[]

| Field | Type | Description |
|------|------|-------------|
| `message` | `string` | Author-supplied context for the aggregated error. Shown under each missing path, or as the conflict text on a block without paths. Required on a block without paths. |
| `paths` | `array<string>` | Dotted scope keys whose values must be present and non-empty. Omit to make the block reject the combination that 'when' describes. |
| `when` | `string` | Expression gating this requirement. Empty means the block applies whenever the parent (facet, config block, or component) is active. Required on a block without paths. |

## terraform[]

| Field | Type | Description |
|------|------|-------------|
| `ordinal` | `integer` | Per-component override of the facet's ordinal for merge precedence. |
| `requires` | `array<object>` | Requirement blocks scoped to this component. Evaluated only when the parent facet is active and this component's 'when' holds. |
| `strategy` | `string` | How this component is merged into the blueprint. 'merge' (default) deep-merges with existing components matching the same Path and Source; 'replace' overwrites; 'remove' deletes only the named non-index fields from the matching component. It never deletes the whole component. A merge with a higher ordinal can add a removed field back. See [Composition order](composition-order.md#removals). One of: `merge`, `replace`, `remove`. |
| `when` | `string` | Expression that gates this component. Empty means the component is always applied when the parent facet matches. |

### terraform[].requires[]

| Field | Type | Description |
|------|------|-------------|
| `message` | `string` | Author-supplied context for the aggregated error. Shown under each missing path, or as the conflict text on a block without paths. Required on a block without paths. |
| `paths` | `array<string>` | Dotted scope keys whose values must be present and non-empty. Omit to make the block reject the combination that 'when' describes. |
| `when` | `string` | Expression gating this requirement. Empty means the block applies whenever the parent (facet, config block, or component) is active. Required on a block without paths. |

## Examples

```yaml
kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  description: AWS platform components
  name: platform-aws
when: platform == 'aws'
config:
  - name: aws
    value:
      region: us-east-1
terraform:
  - inputs:
      cidr: ${aws.cidr ?? '10.0.0.0/16'}
    name: vpc
    path: aws/vpc
    source: core
kustomize:
  - name: aws-load-balancer-controller
    path: addons/aws-lb-controller
    source: core
```

```yaml
kind: Facet
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  description: Adds observability stack when enabled
  name: addon-observability
when: observability.enabled == true
requires:
  - message: Observability is enabled; choose a backend (quickwit, victoriametrics).
    paths:
      - observability.backend
  - message: The quickwit backend does not run on the docker platform.
    when: observability.backend == 'quickwit' && platform == 'docker'
kustomize:
  - name: observability
    path: addons/observability
    source: core
    when: observability.backend == 'quickwit'
```

## See also

- [Blueprint reference](blueprint.md) — for the inherited TerraformComponent and Kustomization fields
- [ConfigMaps](configmaps.md) — flux system ConfigMaps from data keys and files
- [Composition order](composition-order.md) — how ordinal and source depth decide what composes first
- [`apply`](commands/apply.md), [`up`](commands/up.md), [`explain`](commands/explain.md)
- [Lifecycle guide](https://www.windsorcli.dev/contexts/lifecycle)
- Source schema: [pkg/runtime/config/schemas/artifacts/facets.yaml](https://github.com/windsorcli/cli/blob/main/pkg/runtime/config/schemas/artifacts/facets.yaml)
