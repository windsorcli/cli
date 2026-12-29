---
title: "Blueprint"
description: "Top-level blueprint definition."
---

Top-level blueprint definition. Lives at contexts/<context>/blueprint.yaml.
It declares the Terraform components and Flux kustomizations windsor applies
for that context, the sources they draw from, and the variable substitutions
shared across them.

## Fields

| Field | Type | Description |
|------|------|-------------|
| `kind` | `string` | Resource kind, following Kubernetes conventions. Must be 'Blueprint'. **(required)** |
| `apiVersion` | `string` | API schema version. Must be 'blueprints.windsorcli.dev/v1alpha1'. **(required)** |
| `metadata` | `object` | Identity for the blueprint. **(required)** |
| `backend` | `string` | Names the terraform component that terminates the backend's component chain. When set, 'windsor bootstrap' applies the backend component (and every component declared before it) against local state first, then migrates state to the configured remote backend before applying the rest of the graph. In a context's `blueprint.yaml`, this value applies only when no source or facet declares a backend. |
| `configMaps` | `map<object>` | Standalone ConfigMaps, keyed by ConfigMap name. Put the keys of each entry under data. Every kustomization reads these ConfigMaps for PostBuild substitution. A top-level entry cannot have files, input, or namespaces; declare the ConfigMap under a flux system to use them. The flat form, where the entry itself is the map of strings, is deprecated. The CLI reads it and shows a warning. |
| `crds` | `array<string>` | The flat list of vendored CRD references installed from the default/project source (e.g. 'cert-manager-1.16.2'), authored as a bare scalar list — the same form facets use. CRDs carried by an OCI source are not listed here: they ride with that source (see sources[].crds) and install in the background when it is install:true. The provisioner materializes this list into the 'crds' kustomization — pruning disabled, wait enabled — applied ahead of the kustomize: layer so every kustomization sees its CRDs Established first. |
| `exports` | `array<string>` | Config block names that facets of other blueprints can read. A facet of this blueprint must define each name. Facets of other blueprints cannot write an exported block. Each config block that the schema does not declare and that this list does not name is private to this blueprint. Windsor stops composition when a facet of another blueprint reads or writes a private block. |
| `flux` | `array<object>` | System entries — functional layers that each compile to an install Kustomization plus one or more resources-variant Kustomizations. Distinct from 'kustomize:', which is a 1:1 Kustomization passthrough. |
| `kustomize` | `array<object>` | Plain Flux kustomizations included in the blueprint — a 1:1 passthrough: each entry maps to one Kustomization the provisioner applies, in topologically sorted dependsOn order. System entries (install/resources tiers) live under 'flux:' instead. |
| `messages` | `array<object>` | Operator-facing post-run notes contributed by active facets. Carried as raw when/text templates through composition; GenerateResolved evaluates each against composed scope, keeping only when-true entries with interpolated text for the command to print at the end of a run. |
| `repository` | `object` | Repository that 'windsor bootstrap' used to create this blueprint. Windsor reconciles it on a short, continuously-polled interval, unlike 'sources[]', which holds pinned vendor dependencies. This is expected to be a live, actively-pushed branch: changes can land here without any windsor command running. |
| `sources` | `array<object>` | External resources referenced by the blueprint. Each source is an OCI blueprint artifact or a Git repository that contributes Terraform modules and/or kustomize bases consumable by the components below. |
| `substitutions` | `map<string>` | Blueprint-level substitutions injected into 'values-common' and made available to every kustomization via PostBuild substitution. Values may use expression syntax (e.g. '${dns.domain}') resolved against facet config blocks. A value referencing a property marked 'sensitive: true' is rejected at composition time, since substitutions render into a plaintext ConfigMap; use a flux system's secrets: field instead. The same rule applies to substitute/substitutions on kustomize: entries and on flux: install/resources tiers. |
| `terraform` | `array<object>` | Terraform components included in the blueprint, in declaration order. Components are reordered topologically by dependsOn at apply time. |

## metadata

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Blueprint's unique identifier within the project. **(required)** |
| `description` | `string` | One-line overview of what this blueprint provisions. |

## configMaps{}

| Field | Type | Description |
|------|------|-------------|
| `data` | `map<string>` | ConfigMap data. Each key is a data key and each value is a string. |

## flux[]

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | System identifier; tiers compile to '<name>-install' and '<name>-resources[-<variant>]'. **(required)** |
| `configMaps` | `map<object>` | Kubernetes ConfigMaps for this system, keyed by ConfigMap name. The CLI applies each ConfigMap before the owning kustomization. Removing an entry prunes the cluster ConfigMap on the next apply. A change to the data rolls the workloads that read the ConfigMap. |
| `dependsOn` | `array<string>` | Cross-layer edges to other systems (a bare '<other>' resolves to '<other>-install'). Attached to the install tier when present (resources reach them transitively), otherwise to each variant. |
| `destroy` | `boolean / string` | Whether the system's kustomizations are removed on teardown. Defaults to true. |
| `enabled` | `boolean / string` | Include or exclude the whole system. If false, Windsor marks every tier disabled, even a tier that sets enabled to true. windsor apply does not install a disabled tier. Defaults to true. |
| `globalDependency` | `boolean` | When true, every kustomization and system outside this system's own dependency closure is wired to depend on its terminal tier (resources if present, else install). Declares a cluster-wide precondition (e.g. admission policies that must be enforcing before any workload lands) once, instead of repeating it as dependsOn on every consumer. |
| `install` | `object` | Controller/operator tier. Reuses the Kustomization shape — its components/substitute and operational properties (interval, timeout, wait, prune, patches, namespace, …) flow to '<name>-install'; its name/path/dependsOn are derived. When every component prunes to empty, no install Kustomization is emitted. |
| `ordinal` | `integer` | Overrides the facet ordinal for this system's merge precedence. |
| `path` | `string` | Base path; tiers reconcile from '<path>/install' and '<path>/resources'. Defaults to name. |
| `resources` | `array<object>` | Custom-resource tier variants, all sharing '<path>/resources'. |
| `secrets` | `map<object>` | Kubernetes Secrets for this system, keyed by Secret name. Removing an entry prunes the corresponding cluster Secret on next apply; changing an entry's resolved data rolls workloads that reference it. Each Secret has a random key in its windsorcli.dev/checksum-key annotation, which Windsor uses to detect the change. If you delete the Secret or the annotation, the next apply rolls those workloads. If Windsor v0.9.0 to v0.10.3 placed a Secret with a value that is easy to guess, such as a short password, change that value after you upgrade Windsor. Old rollout revisions of a workload can keep an unkeyed checksum of it. |
| `source` | `string` | Name of the source that provides the tier bases. |
| `strategy` | `string` | How a system with this name merges across facets. Defaults to merge. 'remove' deletes only the named dependsOn entries, install fields, and resources variants, and never deletes the whole system. See [Composition order](composition-order.md#removals). One of: `merge`, `replace`, `remove`. |
| `when` | `string` | Gates the system; combined (AND) with each resources variant's condition. |

### flux[].configMaps{}

| Field | Type | Description |
|------|------|-------------|
| `data` | `map<string>` | ConfigMap data. Each value is an expression with facet scope. A value that references a sensitive property is an error. |
| `files` | `array<string>` | Glob patterns. Each pattern is an expression. A './' or '../' pattern matches under the template root, from the folder of the facet file. Any other relative pattern matches under the project root. Each match becomes a data key named by its base name. A later pattern replaces the keys of an earlier pattern. Only a facet can set this field. |
| `input` | `string` | Expression whose value templates the matched template-root files, as yamlString(path, input) does. The CLI never templates project-root files. Only a facet can set this field. |
| `namespaces` | `array<string>` | Namespaces to place this ConfigMap into. Empty means the single namespace that the owning kustomization creates. Each named namespace must be one that the kustomization creates. |

### flux[].install

| Field | Type | Description |
|------|------|-------------|
| `components` | `array<string>` | Kustomize components to compose into the install tier. |
| `decryption` | `object` | In-cluster decryption for this tier's manifests, mapping to Flux's spec.decryption. Set provider (e.g. 'sops') and a secretRef naming the in-cluster key Secret. |
| `deleteTimeout` | `string` | Delete-wait timeout override for destroy. Set it when delete outlasts install. Falls back to a timeout-derived heuristic when unset. |
| `destroy` | `boolean / string` | Whether to delete this tier during 'windsor down'. Boolean or expression. Defaults to true. |
| `destroyOnly` | `boolean` | When true, this tier only runs during destroy operations. |
| `enabled` | `boolean / string` | Whether to include this tier in the final blueprint. Boolean or expression. If false, Windsor does not install it. Defaults to true. |
| `force` | `boolean` | Force-apply resources Flux would otherwise refuse to update. |
| `healthCheckExprs` | `array<object>` | CEL health checks for custom resources kstatus cannot evaluate — those exposing no status.observedGeneration and no Reconciling/Stalled condition, which kstatus reports healthy the moment they are applied. Each entry gates 'wait' on the named resource kind, and with it any dependsOn edge pointing at this kustomization. |
| `healthChecks` | `array<object>` | External resources to wait on before Ready, such as one a HelmRelease this kustomization applies creates indirectly. Any entry here disables 'wait' over this kustomization's own applied resources; it waits only on the resources named here instead. |
| `interval` | `string` | Reconciliation interval as a Go duration string (e.g. '5m', '1h'). |
| `namespace` | `string` | Namespace where the Flux Kustomization object lives. Defaults to the gitops namespace. |
| `patches` | `array<object>` | Strategic-merge or Flux-style patches applied to this tier. |
| `prune` | `boolean` | Garbage-collect resources removed from the source. Defaults to true. |
| `retryInterval` | `string` | Duration to wait before retrying a failed reconciliation (e.g. '2m'). |
| `source` | `string` | Source override for this tier. Defaults to the system source. |
| `substitute` | `map<string>` | PostBuild substitutions (preferred spelling); merges with substitutions. |
| `substitutions` | `map<string>` | PostBuild variable substitutions for this tier. |
| `targetNamespace` | `string` | Populates spec.targetNamespace, overriding the namespace of reconciled resources. |
| `timeout` | `string` | Maximum duration for a single reconciliation attempt. Defaults to 10m. |
| `wait` | `boolean` | Wait for resources to settle before declaring reconciliation complete. |

#### flux[].install.decryption

| Field | Type | Description |
|------|------|-------------|
| `provider` | `string` | Decryption backend, e.g. 'sops'. **(required)** |
| `secretRef` | `object` | Names the in-cluster Secret holding the decryption key. |

#### flux[].install.decryption.secretRef

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | The Secret's name, resolved in the tier's namespace. |

#### flux[].install.healthCheckExprs[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the custom resource under evaluation. |
| `current` | `string` | CEL expression matching the resource's desired state. |
| `failed` | `string` | CEL expression matching a resource that failed to converge. |
| `inProgress` | `string` | CEL expression matching a resource still converging. |
| `kind` | `string` | Kind of the custom resource under evaluation. |

#### flux[].install.healthChecks[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the resource to wait on. |
| `kind` | `string` | Kind of the resource to wait on. |
| `name` | `string` | Name of the resource to wait on. |
| `namespace` | `string` | Namespace of the resource. Defaults to the kustomization's own namespace. |

#### flux[].install.patches[]

| Field | Type | Description |
|------|------|-------------|
| `patch` | `string` |  |
| `path` | `string` |  |
| `target` | `object` |  |

### flux[].resources[]

| Field | Type | Description |
|------|------|-------------|
| `components` | `array<string>` | Kustomize components to compose into this variant. |
| `decryption` | `object` | In-cluster decryption for this variant's manifests, mapping to Flux's spec.decryption. Set provider (e.g. 'sops') and a secretRef naming the in-cluster key Secret. |
| `deleteTimeout` | `string` | Delete-wait timeout override for destroy. Set it when delete outlasts install. Falls back to a timeout-derived heuristic when unset. |
| `dependsOn` | `array<string>` | Extra cross-layer edges, appended to the implicit install edge. |
| `destroy` | `boolean / string` | Whether to delete this variant during 'windsor down'. Boolean or expression. Defaults to true. |
| `destroyOnly` | `boolean` | When true, this variant only runs during destroy operations. |
| `enabled` | `boolean / string` | Whether to include this variant in the final blueprint. Boolean or expression. If false, Windsor does not install it. Defaults to true. |
| `force` | `boolean` | Force-apply resources Flux would otherwise refuse to update. |
| `healthCheckExprs` | `array<object>` | CEL health checks for custom resources kstatus cannot evaluate — those exposing no status.observedGeneration and no Reconciling/Stalled condition, which kstatus reports healthy the moment they are applied. Each entry gates 'wait' on the named resource kind, and with it any dependsOn edge pointing at this kustomization. |
| `healthChecks` | `array<object>` | External resources to wait on before Ready, such as one a HelmRelease this kustomization applies creates indirectly. Any entry here disables 'wait' over this kustomization's own applied resources; it waits only on the resources named here instead. |
| `interval` | `string` | Reconciliation interval as a Go duration string (e.g. '5m', '1h'). |
| `name` | `string` | Variant suffix ('<system>-resources-<name>'); omit for a single unnamed variant. |
| `namespace` | `string` | Namespace where the Flux Kustomization object lives. Defaults to the gitops namespace. |
| `patches` | `array<object>` | Strategic-merge or Flux-style patches applied to this variant. |
| `prune` | `boolean` | Garbage-collect resources removed from the source. Defaults to true. |
| `retryInterval` | `string` | Duration to wait before retrying a failed reconciliation (e.g. '2m'). |
| `source` | `string` | Source override for this variant. Defaults to the system source. |
| `substitute` | `map<string>` | PostBuild substitutions (preferred spelling); merges with substitutions. |
| `substitutions` | `map<string>` | PostBuild variable substitutions for this variant. |
| `targetNamespace` | `string` | Populates spec.targetNamespace, overriding the namespace of reconciled resources. |
| `timeout` | `string` | Maximum duration for a single reconciliation attempt (e.g. '10m'). |
| `wait` | `boolean` | Wait for resources to settle before declaring reconciliation complete. |
| `when` | `string` | Gates the variant; combined (AND) with the system's condition. |

#### flux[].resources[].decryption

| Field | Type | Description |
|------|------|-------------|
| `provider` | `string` | Decryption backend, e.g. 'sops'. **(required)** |
| `secretRef` | `object` | Names the in-cluster Secret holding the decryption key. |

#### flux[].resources[].decryption.secretRef

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | The Secret's name, resolved in the variant's namespace. |

#### flux[].resources[].healthCheckExprs[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the custom resource under evaluation. |
| `current` | `string` | CEL expression matching the resource's desired state. |
| `failed` | `string` | CEL expression matching a resource that failed to converge. |
| `inProgress` | `string` | CEL expression matching a resource still converging. |
| `kind` | `string` | Kind of the custom resource under evaluation. |

#### flux[].resources[].healthChecks[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the resource to wait on. |
| `kind` | `string` | Kind of the resource to wait on. |
| `name` | `string` | Name of the resource to wait on. |
| `namespace` | `string` | Namespace of the resource. Defaults to the kustomization's own namespace. |

#### flux[].resources[].patches[]

| Field | Type | Description |
|------|------|-------------|
| `patch` | `string` |  |
| `path` | `string` |  |
| `target` | `object` |  |

### flux[].secrets{}

| Field | Type | Description |
|------|------|-------------|
| `data` | `map<string>` | Secret data: data key -> expression resolved at apply time (a '${...}' config reference, a secret() call, or an env("NAME") lookup), never a plaintext literal, and never rendered or written in plaintext. Materializes as an Opaque Secret by default; a '.dockerconfigjson' key, or 'docker-username' plus 'docker-password' (optional 'docker-server', defaulting to 'ghcr.io'), materializes as kubernetes.io/dockerconfigjson instead, for use as an imagePullSecret. |
| `namespaces` | `array<string>` | Namespaces to place this Secret into. Empty means auto-resolve the single namespace the owning kustomization creates; each named namespace must be one that kustomization provably created. |
| `type` | `string` | Kubernetes Secret type. Empty means the type comes from the data keys. kubernetes.io/tls needs the tls.crt and tls.key data keys. One of: `Opaque`, `kubernetes.io/tls`. |

## kustomize[]

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Identifier for the kustomization; referenced by dependsOn. **(required)** |
| `components` | `array<string>` | Kustomize components to compose into this kustomization. |
| `decryption` | `object` | In-cluster decryption for this kustomization's manifests, mapping to Flux's spec.decryption. Set provider (e.g. 'sops') and a secretRef naming the in-cluster key Secret; kustomize-controller then decrypts encrypted files in the source during reconciliation. |
| `deleteTimeout` | `string` | Delete-wait timeout override for destroy. Set it when delete outlasts install (e.g. '45m' for a managed database). Falls back to a timeout-derived heuristic when unset. |
| `dependsOn` | `array<string>` | Names of kustomizations that must reconcile before this one. |
| `destroy` | `boolean / string` | Whether to delete this kustomization during 'windsor down' / 'windsor destroy'. Boolean or expression. Defaults to true. |
| `destroyOnly` | `boolean` | When true, the kustomization only runs during destroy. Useful for teardown-only resources (e.g. cleanup jobs). |
| `enabled` | `boolean / string` | Whether to include this kustomization in the final blueprint. Boolean or expression. If false, Windsor does not install it. Defaults to true. |
| `force` | `boolean` | Force-apply resources Flux would otherwise refuse to update. |
| `healthCheckExprs` | `array<object>` | CEL health checks for custom resources kstatus cannot evaluate — those exposing no status.observedGeneration and no Reconciling/Stalled condition, which kstatus reports healthy the moment they are applied. Each entry gates 'wait' on the named resource kind, and with it any dependsOn edge pointing at this kustomization. |
| `healthChecks` | `array<object>` | External resources to wait on before Ready, such as one a HelmRelease this kustomization applies creates indirectly. Any entry here disables 'wait' over this kustomization's own applied resources; it waits only on the resources named here instead. |
| `interval` | `string` | Reconciliation interval, expressed as a Go duration string (e.g. '5m', '1h'). Defaults to 1m when source is unset (falls back to the blueprint's own repository, presumed live and actively pushed); defaults to 1h when source names a vendor entry (presumed pinned and explicitly re-triggered rather than continuously tracked). |
| `namespace` | `string` | Namespace where the Flux Kustomization object itself lives. Defaults to the gitops namespace. DependsOn references always resolve in the gitops namespace; cross-namespace dependencies are not supported. |
| `patches` | `array<object>` | Strategic-merge or Flux-style patches applied to the kustomization. Each entry takes one of two forms: a 'path:' to a patch file relative to the file that declares it, or a 'patch:' inline YAML body with an optional 'target:' selector (kind / name / namespace). |
| `path` | `string` | Path within the source containing the kustomize base. Defaults to name. |
| `prune` | `boolean` | Garbage-collect resources removed from the source. Defaults to true. |
| `retryInterval` | `string` | Duration to wait before retrying a failed reconciliation (e.g. '2m'). |
| `source` | `string` | Name of the source (from the sources list) that provides this kustomization. Defaults to the blueprint's primary source when unset. |
| `substitute` | `map<string>` | Preferred spelling of substitutions (matching Flux postBuild.substitute); both merge into the same map. |
| `substitutions` | `map<string>` | PostBuild variable substitutions for this kustomization. Collected into a 'values-<name>' ConfigMap that Flux substitutes from. |
| `targetNamespace` | `string` | Populates spec.targetNamespace, instructing Flux to override the namespace of every resource reconciled by this kustomization. |
| `timeout` | `string` | Maximum duration for a single reconciliation attempt (e.g. '10m'). |
| `wait` | `boolean` | Wait for resources to settle before declaring reconciliation complete. |

### kustomize[].decryption

| Field | Type | Description |
|------|------|-------------|
| `provider` | `string` | Decryption backend, e.g. 'sops'. **(required)** |
| `secretRef` | `object` | Names the in-cluster Secret holding the decryption key. |

#### kustomize[].decryption.secretRef

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | The Secret's name, resolved in the kustomization's namespace. |

### kustomize[].healthCheckExprs[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the custom resource under evaluation. |
| `current` | `string` | CEL expression matching the resource's desired state. |
| `failed` | `string` | CEL expression matching a resource that failed to converge. |
| `inProgress` | `string` | CEL expression matching a resource still converging. |
| `kind` | `string` | Kind of the custom resource under evaluation. |

### kustomize[].healthChecks[]

| Field | Type | Description |
|------|------|-------------|
| `apiVersion` | `string` | APIVersion of the resource to wait on. |
| `kind` | `string` | Kind of the resource to wait on. |
| `name` | `string` | Name of the resource to wait on. |
| `namespace` | `string` | Namespace of the resource. Defaults to the kustomization's own namespace. |

### kustomize[].patches[]

| Field | Type | Description |
|------|------|-------------|
| `patch` | `string` | Inline patch body as YAML (Flux format). |
| `path` | `string` | Path to a patch file, relative to the file that declares it. A JSON 6902 file with no kind needs 'target:'. |
| `target` | `object` | Selector for the patch (Flux format). Used with 'patch:'. |

## messages[]

| Field | Type | Description |
|------|------|-------------|
| `text` | `string` | The message body, expression-evaluated against composed scope. **(required)** |
| `when` | `string` | Optional expression gating whether this message renders. Empty means always. |

## repository

| Field | Type | Description |
|------|------|-------------|
| `ref` | `object` | A specific version or state of a repository or source (one of branch / tag / semver / commit). |
| `secretName` | `string` | Name of a Flux secret holding credentials for the repository. |
| `url` | `string` | Repository URL. |

### repository.ref

| Field | Type | Description |
|------|------|-------------|
| `branch` | `string` | Branch to follow. |
| `commit` | `string` | Specific commit SHA. |
| `name` | `string` | Named reference. |
| `semver` | `string` | Semver constraint (e.g. '>=1.0.0'). |
| `tag` | `string` | Specific tag. |

## sources[]

| Field | Type | Description |
|------|------|-------------|
| `name` | `string` | Identifier for the source; referenced by 'source:' on terraform / kustomize components. **(required)** |
| `crds` | `array<string>` | CRD references this source vendors at <source>/kustomize/crds/<ref>, populated by the composer from the source's included facets. When the source is install:true the provisioner installs them in the background as a 'crds-<name>' kustomization bound to this source, so the blueprint need not list them. |
| `install` | `boolean / string` | For OCI sources, whether to merge this source's components into the final blueprint. Accepts a boolean (true/false) or an expression (e.g. '${some.condition ?? true}') evaluated against facet config. Defaults to true. Has no effect on Git sources. |
| `pathPrefix` | `string` | Path prefix applied to the source. Defaults to 'terraform' when unset. |
| `ref` | `object` | A specific version or state of a repository or source (one of branch / tag / semver / commit). |
| `secretName` | `string` | Name of a Flux secret holding credentials for the source. |
| `url` | `string` | Source location. Accepts Git URLs and OCI URLs (oci://registry/repo:tag). |

### sources[].ref

| Field | Type | Description |
|------|------|-------------|
| `branch` | `string` | Branch to follow. |
| `commit` | `string` | Specific commit SHA. |
| `name` | `string` | Named reference. |
| `semver` | `string` | Semver constraint (e.g. '>=1.0.0'). |
| `tag` | `string` | Specific tag. |

## terraform[]

| Field | Type | Description |
|------|------|-------------|
| `path` | `string` | Path of the module within the source. **(required)** |
| `dependsOn` | `array<string>` | IDs of components that must apply before this one. |
| `destroy` | `boolean / string` | Whether to destroy this component during 'windsor down' / 'windsor destroy'. Boolean (true/false) or expression (e.g. '${cluster.destroy ?? true}'). Defaults to true. |
| `enabled` | `boolean / string` | Whether to include this component in the final blueprint. Boolean (true/false) or expression. Defaults to true. Apply, plan, and destroy skip a disabled component, so its resources stay. Windsor warns when the local state of a disabled component has resources. It does not check remote state. |
| `inputs` | `object` | Module input values. Plain values pass through as literals; values using '${expr}' syntax are evaluated against facet config at apply time. Used to generate tfvars and not written to the final context blueprint.yaml. |
| `name` | `string` | Optional name. When set, becomes the unique identifier for the component (used by dependsOn and context variables) instead of path. |
| `parallelism` | `integer / string` | Caps concurrent operations during 'terraform apply' / 'terraform destroy' for this component (the -parallelism flag). Integer or expression (e.g. '${cluster.parallelism ?? 10}'). |
| `source` | `string` | Name of the source (from the sources list) that provides this module. |

## Examples

```yaml
kind: Blueprint
apiVersion: blueprints.windsorcli.dev/v1alpha1
metadata:
  description: Local workstation blueprint
  name: local
sources:
  - name: core
    url: oci://ghcr.io/windsorcli/core:v0.8.0
  - name: modules
    ref:
      branch: main
    url: github.com/org/terraform-modules
terraform:
  - inputs:
      cluster_name: local
    name: cluster
    path: cluster/talos
    source: core
  - dependsOn:
      - cluster
    name: dns
    path: dns/coredns
    source: core
kustomize:
  - name: flux-system
    path: flux-system
    source: core
  - dependsOn:
      - flux-system
    name: dns
    path: dns
    source: core
substitutions:
  external_domain: example.test
```

## See also

- [Facets reference](facets.md), [Metadata reference](metadata.md), [Schema reference](https://www.windsorcli.dev/blueprints/schema)
- [ConfigMaps](configmaps.md) — flux system ConfigMaps from data keys and files
- [Contexts directory](contexts.md) — `schema.yaml`, the JSON Schema that validates context input values
- [`apply`](commands/apply.md), [`up`](commands/up.md), [`bootstrap`](commands/bootstrap.md), [`destroy`](commands/destroy.md)
- [`show blueprint`](commands/show-blueprint.md), [`explain`](commands/explain.md)
- [Lifecycle guide](https://www.windsorcli.dev/contexts/lifecycle), [Sharing blueprints](https://www.windsorcli.dev/blueprints/sharing)
- Source schema: [pkg/runtime/config/schemas/artifacts/blueprint.yaml](https://github.com/windsorcli/cli/blob/main/pkg/runtime/config/schemas/artifacts/blueprint.yaml)
