---
title: "windsor bundle"
description: "Bundle the blueprint into a .tar.gz archive."
---

```sh
windsor bundle [flags]
```

Bundle the current blueprint into a .tar.gz archive for sharing or offline deployment.

Uses metadata.yaml ('name', 'version') to derive the output filename when --tag is not given. If neither is set, --tag is required.

When --output is a directory, the filename is derived from the tag.

Before it bundles, the command warns about kustomization paths and components that the project lacks, and about kustomize directories under contexts/. Manifests belong in <project>/kustomize/. It also warns when a facet ConfigMap reads project files, because the archive does not include them.

The archive holds artifact-manifest.cdx.json, a CycloneDX BOM of the charts and images of the blueprint and its oci:// sources. The command pulls each uncached source. It reads the digest of each tag with no digest from its registry or Helm repository. It reads from the original registries, and not from the mirrors in registries. It does not use a cached source that another command pulled from a mirror.

With --air-gap, the command writes a directory in place of the archive. The directory holds the images, the charts, and the blueprints of the current context in an OCI image layout, for a site with no internet. The file bundle.cdx.json lists each artifact and each file with its digest. The command stops when the directory is not empty, and when the blueprint names an image digest that no artifact tag lists. No command can install from this directory yet.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--air-gap` | `false` | Write a directory with the images, the charts, and the blueprints of the context, for a site with no internet. |
| `--arch` | `""` | CPU type of the cluster with --air-gap: amd64, arm64 or all. The platform sets the default. |
| `-o`, `--output` | `.` | Output path for the archive. May be a file or a directory. With --air-gap, a new directory, which is required. |
| `-t`, `--tag` | `""` | Tag in 'name:version' form. Required when metadata.yaml lacks name or version. |

## Examples

```sh
# Bundle using metadata.yaml for name/version, into the current directory
windsor bundle

# Explicit tag, auto-generated filename
windsor bundle -t myapp:v1.0.0

# Explicit tag, explicit output path
windsor bundle -t myapp:v1.0.0 -o ./dist/myapp-v1.0.0.tar.gz

# Tag set, output is a directory (filename auto-generated)
windsor bundle -t myapp:v1.0.0 -o ./dist/

# Directory for a site with no internet
windsor bundle --air-gap -o ./prod-v1.4.0

# The same, for a cluster with amd64 and arm64 nodes
windsor bundle --air-gap --arch all -o ./prod-v1.4.0
```

## See also

- [Metadata reference](../metadata.md)
- [`push`](push.md), [`show artifacts`](show-artifacts.md)
- Source: [cmd/bundle.go](https://github.com/windsorcli/cli/blob/main/cmd/bundle.go)
