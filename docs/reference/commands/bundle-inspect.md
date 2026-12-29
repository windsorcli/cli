---
title: "windsor bundle inspect"
description: "Check the signature and every file of an air-gapped bundle"
---

```sh
windsor bundle inspect <directory> [flags]
```

Check the signature of an air-gapped bundle, then the size and SHA-256 digest of every file. The command fails when a file is changed, missing or added, and names the file. It needs no project and no network, and it writes nothing.

--trust-key gives the key fingerprint from the trust sheet. Without it, the command uses the key that the context recorded in trusted-bundle-key. It reads that file only when the project directory itself is trusted, and is not inside the bundle. Otherwise it uses the next project above, or the global context. The command fails when another key signed the bundle. When there is no trusted key, compare the fingerprint in the report with the trust sheet.

The command refuses a bundle with no signature. --allow-unsigned accepts one for this run, but not with --trust-key or in a context with a recorded key. No flag accepts a wrong signature or a changed file.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--allow-unsigned` | `false` | Accept a bundle with no signature for this run |
| `--trust-key` | `""` | Fingerprint of the key that must have signed the bundle, from the trust sheet |

## Examples

```sh
# Check a bundle with the fingerprint from the trust sheet
windsor bundle inspect ./bundle --trust-key SHA256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU

# Check a bundle and compare the printed fingerprint with the trust sheet
windsor bundle inspect ./bundle

# Check the files of a bundle that has no signature
windsor bundle inspect ./bundle --allow-unsigned
```

## See also

- [`bundle`](bundle.md), [`bundle copy`](bundle-copy.md)
- Source: [cmd/bundle_inspect.go](https://github.com/windsorcli/cli/blob/main/cmd/bundle_inspect.go)
