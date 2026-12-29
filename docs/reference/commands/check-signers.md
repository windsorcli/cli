---
title: "windsor check signers"
description: "Compare the signer lists with the images of the blueprint."
---

```sh
windsor check signers
```

Read contexts/_template/signers.yaml, and the signer list in each oci:// source. Compare the lists with the images of 'windsor show artifacts --all'.

The command fails when no list has an image of the local blueprint, or when two lists expect different signers for an image. It also fails for a malformed or duplicate entry in a list, and for an unused entry in the local list.

The command verifies no signature. 'windsor bundle --air-gap' verifies the signature of each image.

## Examples

```sh
# Check the signer list of the blueprint
windsor check signers
```

## See also

- [Signers reference](../signers.md)
- [`bundle`](bundle.md), [`show artifacts`](show-artifacts.md)
- Source: [cmd/check.go](https://github.com/windsorcli/cli/blob/main/cmd/check.go)
