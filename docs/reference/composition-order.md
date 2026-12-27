---
title: "Composition order"
description: "How facets and components are ordered when blueprints compose, within a blueprint and across its sources."
---

Two independent levels decide what composes before what. Keeping them
apart is the whole trick: `ordinal` orders facets **within a single
blueprint**, and source depth orders **across blueprints**.

| Level | Question it answers | Mechanism |
|------|------|------|
| Within one blueprint | Which of my own facets goes first? | `ordinal`, derived from the file basename, tie-broken by `metadata.name` |
| Across blueprints | Does my source's work land before mine? | Source depth — a source composes before the blueprint that references it |

An `ordinal` never crosses a source boundary. A downstream facet cannot
give itself a low ordinal to compose ahead of the source it extends.

## How composition runs

```
1. Load      Each source becomes its own loader. Sources that themselves
             declare sources: are resolved recursively.

2. Process   Facets are evaluated once per source. Within that source
             they sort by ordinal, then by name. Every component it
             contributes is stamped with its source name ("" for the
             blueprint you are composing).

3. Merge     With a context blueprint.yaml, the per-source blueprints
             merge in the order of its sources: list. A source that
             only another source names merges just before that one.
             The local template merges after the listed sources.
             Without a context blueprint.yaml, initializer blueprints
             merge first, then the other sources, each group in
             dependency order, then by source name. Your own blueprint
             merges last.
             Same-named components merge rather than duplicate.

4. Order     Components sort topologically on dependsOn, then cluster by
             name prefix (every addon-* together, alphabetically inside
             the cluster). This step does not consider source.

5. Depth     Components stably sort by source depth. This runs last.
```

Step 2 is the one that surprises people. Facets from different sources
are never in the same sort, so the ordinal table cannot rank a source's
facets against yours — they are evaluated in separate passes and only
meet at the merge in step 3.

## Component order

Kustomize applies the `components` of a kustomization in list order. A patch
component MUST follow the component that creates its target. Windsor keeps the
declared order, and a component name has no effect on it:

- Facets of one source add their components by `ordinal`, then by facet name.
  An entry that sets its own `ordinal:` uses that value. The components of one
  entry keep the declared order.
- A source adds the components of its blueprint.yaml before the components of
  its facets.
- Sources add their components in merge order (step 3).
- A context `blueprint.yaml` that overrides a kustomization or a flux tier adds
  its new components at the end, in the order that the override declares them.

A duplicate component keeps its first position.

## Removals

A terraform, kustomization, or flux system entry with `strategy: remove`
deletes only the fields that it names. It never deletes a whole entry, so
a remove that names no fields changes nothing.

Inside one source, the ordinal decides:

- A remove strips its fields from the facets with an equal or lower
  ordinal, and from the blueprint.yaml of its source.
- A merge with a higher ordinal can add a removed field back.

An entry `ordinal:` sets the ordinal of that one entry. Windsor merges the
entries of a source in the order of their own ordinals, so a remove compares
its ordinal with the ordinal of the entry that added each field. An entry
`ordinal:` also stays inside its source, as the facet `ordinal:` does.

A remove also applies to the sources that Windsor processes before its own
source. Thus a facet can remove a kustomize component, a patch, a terraform
input, a dependency, or an install-tier field that a source contributes.

- Windsor processes the facets of the sources in dependency order. Sources
  with no dependency between them sort by name, and your own blueprint is
  last. This order can differ from the merge order in step 3.
- A remove has no effect on a source that Windsor processes after its own
  source.

## Source depth

Depth is distance in the reference graph:

- A source that references nothing else is depth 0.
- A source is one deeper than the deepest source it references.
- The blueprint you are composing is deepest of all.

A component inherits the depth of the source that contributed it. A
component whose source is not in the graph is treated as depth 0,
because nothing establishes it as layered on top of anything.

The depth sort is stable, so within one depth nothing moves and each
source keeps its own tier order. Dependencies flow from a referencing
blueprint down into its sources, so ordering by ascending depth already
places every dependency ahead of the components that depend on it.

Sources are walked in sorted order, and a source caught in a reference
cycle is pinned to depth 0, so a cyclic graph resolves to the same
depths on every run.

## Worked example

A `manager` blueprint references `core`. Core ships `addon-object-store`
and `addon-private-ca`; manager adds `addon-omni`. All three are
`addon-` facets, so all three carry ordinal 400.

Without the depth step, step 4 clusters the three under the `addon`
prefix and alphabetizes them:

```
addon-object-store   (core)
addon-omni           (manager)   <- stranded mid-list
addon-private-ca     (core)
```

Core is depth 0 and manager is depth 1, so the depth step lifts
manager's contribution to the end without disturbing core's own order:

```
addon-object-store   (core)
addon-private-ca     (core)
addon-omni           (manager)
```

Extending a blueprint now means composing after it, with no reserved
ordinal band to memorize and nothing for a new upstream layer to break.

## Config block scope

Each blueprint owns the config blocks that its facets define. Windsor
puts every block name into one of three groups:

| Group | Declared in | Facets of other blueprints |
|---|---|---|
| Schema value | the `schema.yaml` of any blueprint | can read and write it |
| Export | `exports:` in the owner's `blueprint.yaml` | can read it, cannot write it |
| Private | neither | cannot read or write it |

An operator sets only schema values. A blueprint exports a value that
it computes, such as an issuer URL, so that the value is shared without
becoming an operator input:

```yaml
# core: contexts/_template/blueprint.yaml
exports:
  - identity_effective
```

Windsor checks the facet text before composition. Composition stops
when one of these is true:

- A facet reads or writes a private block of another blueprint.
- A facet writes an exported block of another blueprint.
- Two blueprints define the same block name, and the schema does not
  declare it.
- A blueprint exports a name that none of its facets define.

The error names the facet, the block, and the blueprint that owns it.

## Common confusions

**"I set a lower ordinal so my facet runs first."** Ordinal only orders
facets inside one blueprint. Against a source, depth decides, and depth
wins.

**"My facet ties with the source's facets."** They never tie, because
they are never compared. Each source is processed on its own, and the
ordering between them comes from depth.

**"I need to feed a value into a source's facets."** Set it in context
configuration rather than reaching backwards with an ordinal. Context
values are in scope for every facet regardless of depth. A facet can
also write a schema value that the source reads.

**"Single-source projects behave differently now."** They do not. With
no referencing blueprint every component sits at depth 0, so the depth
step changes nothing.

## See also

- [Facets reference](facets.md) — facet fields, including `ordinal`
- [Blueprint reference](blueprint.md) — the composed blueprint
- [Contexts directory](contexts.md) — where facets live on disk
