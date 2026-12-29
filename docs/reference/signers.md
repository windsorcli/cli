---
title: "Signers"
description: "Optional signers.yaml file that names the expected signer of each image, at contexts/_template/signers.yaml."
---

A blueprint author writes the expected signer of each image in
`contexts/_template/signers.yaml`. `windsor bundle` and `windsor push` include
the file in the blueprint artifact. `windsor bundle --air-gap` verifies the
signature of each image against the list, and `windsor check signers` compares
the list with the images of the blueprint.

## Fields

| Field | Type | Description |
|------|------|-------------|
| `signers` | `array<object>` | Entries of the list. |

## signers[]

An entry MUST have exactly one of `identity`, `identityRegexp`, `key`, or
`signed: false`.

| Field | Type | Description |
|------|------|-------------|
| `prefix` | `string` | Images that the entry applies to, with the registry host. A prefix that ends with `/` matches each repository below it. Another prefix matches one full repository. **(required)** |
| `identity` | `string` | Identity in the certificate of a keyless signature, such as a workflow URL or an email address. |
| `identityRegexp` | `string` | Regular expression for the identity. It MUST match the whole identity. |
| `issuer` | `string` | OIDC issuer in the certificate. Required with `identity` and `identityRegexp`, and not allowed in other entries. |
| `key` | `string` | Public key of the publisher in PEM format. ECDSA, RSA, and Ed25519 keys are valid. |
| `digestAlgorithm` | `string` | Digest algorithm of a signature by `key`: `sha256`, `sha384`, or `sha512`. Default `sha256`. Only an entry with `key` can have it. |
| `signatures` | `string` | Full repository that holds the signatures. Default is the repository of the image. Not allowed with `signed: false`. |
| `signed` | `boolean` | `false` when the publisher does not sign the images. `true` is not valid. |

When several prefixes in a list match an image, the longest one applies.
An official Docker Hub image has the path `docker.io/library/`.

Windsor refuses a list with an unknown field, a malformed entry, or two entries
for one prefix.

## Lists of several blueprints

Windsor reads the list of the project and of each blueprint under `sources:`. A
blueprint inherits the entries of its sources, so its own list needs only the
images that it adds.

When two lists have an entry for the same image, the entries MUST expect the
same signer. Windsor stops with an error that names the image and the two
blueprints if they differ. `signed: false` also differs from an entry with a
signer, so a blueprint cannot turn off the check of a source.

## Results in a bundle

`windsor bundle --air-gap` verifies the signature of the image digest that it
records in `bundle.json`. For a multi-platform image, that is the digest of the
index. The command writes the result to the `signature` field of the image. When a
list has an entry for the image, `blueprint` in that field names the list.

| `status` | Description |
|------|-------------|
| `verified` | The expected signer signed the image. The entry also has the identity and issuer, or the key fingerprint. |
| `unsigned` | The list has `signed: false` for the image. |
| `unlisted` | No list has an entry for the image. |
| `unverified` | The image has no signature by the expected signer, and the builder used `--allow-unverified`. `reason` has the fault, and `expected` has the signer in the list. |

When an image has no signature or a different signer, the command checks the
other images and then stops. The error names each image that failed, with the
reason and the expected signer. An SBOM or a provenance attestation is not an
image signature.

Ask the publisher about the signature first. To write the bundle with these
images, add `--allow-unverified`. The flag applies to the full run, and the
command prints a warning for each image. `windsor bundle inspect` also names
the `unverified` and `unlisted` images, up to 20 of each.

The flag does not apply to these faults:

- Two signer lists conflict.
- Windsor cannot read the signatures from the registry.

Windsor does not compare the image name in the signature with the repository. If
a blueprint sets only a tag, a registry mirror can serve another image that the
same publisher signed. Set the digest of the image to prevent this.

## Examples

```yaml
signers:
  # Keyless signatures by one workflow
  - prefix: ghcr.io/example/
    identity: https://github.com/example/images/.github/workflows/release.yaml@refs/heads/main
    issuer: https://token.actions.githubusercontent.com

  # Keyless signatures by the release workflow at any version tag
  - prefix: ghcr.io/example/operator
    identityRegexp: https://github\.com/example/operator/\.github/workflows/release\.yaml@refs/tags/v.+
    issuer: https://token.actions.githubusercontent.com

  # Signatures by a key, in a separate repository
  - prefix: registry.example.com/database/
    key: |
      -----BEGIN PUBLIC KEY-----
      MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE...
      -----END PUBLIC KEY-----
    signatures: registry.example.com/signatures

  # Images that the publisher does not sign
  - prefix: docker.io/library/
    signed: false
```

## See also

- [`windsor check signers`](commands/check-signers.md), [`windsor bundle`](commands/bundle.md)
- [Contexts reference](contexts.md), [Metadata reference](metadata.md)
