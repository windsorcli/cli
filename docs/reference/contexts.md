---
title: "Contexts directory"
description: "On-disk layout of contexts/ at the project root."
---

`contexts/` lives at the project root. It holds one subdirectory per
context (`contexts/<name>/`) plus a shared `contexts/_template/`
directory that supplies the blueprint template the runtime expands for
every context.

## Layout

```
contexts/
├── _template/                              shared blueprint template
│   ├── blueprint.yaml                      component + kustomization definitions
│   ├── metadata.yaml                       artifact metadata (name, version, description)
│   ├── signers.yaml                        expected signer of each image
│   ├── schema.yaml                         JSON Schema for context input values
│   ├── tests/<name>.test.yaml              composition-test fixtures
│   ├── terraform/<path>/                   local Terraform modules
│   └── kustomize/<path>/                   kustomization bases and patches
└── <context-name>/                         per-context configuration and credentials
    ├── blueprint.yaml                      referential blueprint for this context
    ├── values.yaml                         user-set values that feed the schema
    ├── .env                                git-ignored operator env vars (e.g. provider credentials)
    ├── secrets.enc.yaml                    SOPS-encrypted secrets, safe to commit
    ├── secrets.yaml                        tracked by git, encrypt with SOPS before a commit
    ├── terraform/<component-id>.tfvars     user-edited Terraform variable overrides
    ├── terraform/<component-id>.tfvars.json  JSON variant of the above
    ├── terraform/backend.tfvars            optional Terraform backend overrides
    ├── terraform/.env                      git-ignored, Terraform-only env vars
    ├── .aws/{config,credentials}           AWS CLI config + credentials, scoped to this context
    ├── .azure/                             Azure CLI config, scoped to this context
    ├── .gcp/gcloud/                        gcloud CLI config, scoped to this context
    ├── .gcp/service-accounts/default.json  default GCP service-account key
    ├── .kube/config                        kubectl kubeconfig
    ├── .talos/config                       Talos cluster config (cluster.driver=talos)
    ├── .omni/config                        Omni cluster config (platform=omni)
    └── .vsphere/                           vSphere provider session cache, scoped to this context
```

## `_template/`

| Path | Type | Description |
|------|------|-------------|
| `blueprint.yaml` | YAML | Blueprint definition: kind, apiVersion, metadata, terraform components, kustomizations. See [Blueprint reference](blueprint.md). |
| `metadata.yaml` | YAML | Artifact metadata used by `windsor bundle` and `windsor push`. See [Metadata reference](metadata.md). |
| `signers.yaml` | YAML | Expected signer of each image, used by `windsor bundle --air-gap` and `windsor check signers`. See [Signers reference](signers.md). |
| `schema.yaml` | YAML (JSON Schema 2020-12) | Validates the merged values object before render. Also supplies the defaults shown by `windsor show values`. |
| `tests/<name>.test.yaml` | YAML | Composition tests run by `windsor test`. See [Testing reference](testing.md). |
| `terraform/<path>/` | Directory | Local Terraform modules referenced by blueprint components. |
| `kustomize/<path>/` | Directory | Kustomization bases and patches referenced by blueprint kustomizations. |

Windsor reuses the same template across every context. Per-context inputs
live under `contexts/<context-name>/`.

### Marking values sensitive

Add `sensitive: true` to a property in `schema.yaml` to hide its value in command output. These
commands print `<sensitive>` in its place:

- [`windsor show values`](commands/show-values.md)
- [`windsor show blueprint`](commands/show-blueprint.md)
- [`windsor show kustomization`](commands/show-kustomization.md)
- [`windsor explain`](commands/explain.md)

`show blueprint`, `show kustomization`, and `explain` also find the value in a longer string and in
base64, because an expression can copy it to another field. They do not hide a boolean, a value
derived another way (such as a hash), or a value shorter than 4 bytes inside a longer string. The
marker does not change how Windsor stores or resolves the value.

```yaml
properties:
  hetzner:
    properties:
      token:
        type: string
        sensitive: true
```

The marker also works on the `items` of a list and on a property inside a list item.

A `substitutions`/`substitute` value that references a `sensitive: true` property is rejected at
composition time rather than rendered into a plaintext ConfigMap — see the note in the
[Blueprint reference](blueprint.md). The built-in schema marks `nutanix.password` sensitive. Custom
facet and context schemas can mark their own properties.

## `<context-name>/`

| Path | Type | Description |
|------|------|-------------|
| `blueprint.yaml` | YAML | Per-context blueprint metadata. Written by `windsor init`; references the template rather than expanding it. |
| `values.yaml` | YAML | User-supplied values for the schema. Read on every command. `windsor init` and `windsor bootstrap` write it, and so does `windsor up --set`. See [Configuration reference](configuration.md). |
| `terraform/<component-id>.tfvars` | HCL | Operator-authored variable overrides for a Terraform component. Read at plan/apply time. |
| `terraform/<component-id>.tfvars.json` | JSON | JSON-formatted alternative to `.tfvars`. |
| `terraform/backend.tfvars` | HCL | Optional overrides applied to the Terraform backend init. |
| `terraform/.env` | dotenv | Terraform-only operator env vars, auto-git-ignored. See [Terraform-scoped `.env`](#terraform-scoped-env) below. |
| `.env` | dotenv | Operator-supplied environment variables, auto-git-ignored. See [`.env` files](#env-files) below. |
| `secrets.yaml`, `secrets.yml` | YAML | Secrets file, tracked by git. Encrypt it with SOPS before a commit. See [Secrets files](#secrets-files) below. |
| `secrets.enc.yaml`, `secrets.enc.yml` | YAML | SOPS-encrypted secrets file, safe to commit. See [Secrets files](#secrets-files) below. |
| `.aws/config`, `.aws/credentials` | INI | AWS CLI files; the env hook sets `AWS_CONFIG_FILE` and `AWS_SHARED_CREDENTIALS_FILE` so `aws` commands inside the windsor shell write here instead of `~/.aws/`. |
| `.azure/` | Directory | Azure CLI config; `AZURE_CONFIG_DIR` points `az` here. |
| `.gcp/gcloud/` | Directory | gcloud CLI config; `CLOUDSDK_CONFIG` points `gcloud` here. |
| `.gcp/service-accounts/default.json` | JSON | Default GCP service-account key path; overridable via `gcp.credentials_path`. |
| `.kube/config` | YAML | Kubeconfig; `KUBECONFIG` points `kubectl` here. |
| `.talos/config` | YAML | Talos config; `TALOSCONFIG` points `talosctl` here. Present when the blueprint's cluster driver is `talos`. |
| `.omni/config` | YAML | Omni config; `OMNICONFIG` points `omnictl` here. Present when `platform: omni`. |
| `.vsphere/` | Directory | Terraform vSphere provider SOAP/REST session cache; `VSPHERE_VIM_SESSION_PATH` and `VSPHERE_REST_SESSION_PATH` point here with `VSPHERE_PERSIST_SESSION=true`, in project mode only. |

Hidden subdirectories (`.aws/`, `.azure/`, `.gcp/`, `.kube/`,
`.talos/`, `.omni/`, `.vsphere/`) keep CLI state scoped to the context.
Tools invoked through the windsor shell never touch the operator's global
config under `~/`.

The `file()`, `yaml()`, and `yamlString()` expression helpers refuse to read
a file in one of these directories, in any context. They also refuse the
`.terraform/` and `.tfstate/` directories under `.windsor/contexts/`. A
ConfigMap `files` pattern in a facet refuses a symlink that resolves into
one of these directories.

The helpers and the `files` patterns also refuse the secret files of every
context, in any letter case:

- `.env`
- `terraform/.env`
- `secrets.yaml`
- `secrets.yml`

The rule applies at any depth below a folder named `contexts/`, because a
context name can contain a slash. The `contexts/_template/` folder is exempt.
The helpers and the patterns also refuse a symlink that resolves to one of
these files. A facet can read `secrets.enc.yaml` and `secrets.enc.yml`,
because their content is encrypted.

## `.env` files

`contexts/<context-name>/.env` is a per-context, git-ignored dotenv file for
provider environment variables that windsor has no native config for — Hyper-V
(`HYPERV_USER`, `HYPERV_PASSWORD`, `HYPERV_HOST`, …) and vSphere
(`VSPHERE_USER`, `VSPHERE_PASSWORD`, `VSPHERE_SERVER`, …) are the motivating
cases. Use it for credentials/local values; use the `environment:` key in
`contexts/<context-name>/values.yaml` for declarative, version-controlled values
shared with the team (see [Configuration reference](configuration.md)).

- Standard `KEY=VALUE` lines, one per line; `#` starts a comment.
- Values may reference secrets, e.g. `HYPERV_PASSWORD=${secret("op://vault/item/field")}`.
- Loaded on every `windsor env` / `windsor exec` / shell hook invocation, with
  the **lowest precedence** of any environment source — the `environment:` key
  of the context or of the root `windsor.yaml`, and every provider-specific printer (AWS, Azure, GCP,
  Terraform, …) override a same-named `.env` key.
- Windsor warns (without failing) if the file is readable by group or other;
  restrict it to the owner (`chmod 600`).

### Committing `.env` anyway

A team that wants to share `.env` (or `terraform/.env`) through git — for
example, a file whose values are all `secret(...)` references rather than
raw credentials — can add a negation line to the end of
`contexts/<context-name>/.gitignore`:

```
!.env
```

Don't delete the `.env` line itself to do this. Windsor re-adds any missing
line from its managed set on every `windsor init`/`up` (so upgrading to a
newer CLI still protects contexts created by an older one), and deleting the
line would just have it silently reappear. Appending `!.env` after it is
stable: the line is still present, so Windsor leaves the file alone, and
git's own last-match-wins rule un-ignores the file anyway.

## Secrets files

`contexts/<context-name>/secrets.yaml` (or `secrets.yml`) holds values resolved by `secret(...)`
expressions elsewhere in config — the counterpart to `.env` for values that fit a nested YAML
structure rather than a flat key/value dotenv file. Nested keys flatten to dot-path lookups (e.g.
a `database: {password: ...}` entry resolves as `database.password`). Content, not the filename,
decides whether a file is treated as SOPS-encrypted: an operator's own SOPS output can carry
either the `secrets.yaml` or `secrets.enc.yaml` name. Windsor tries to decrypt every
`secrets*.yaml`/`secrets*.yml` file it finds, in the order above.

Windsor registers the SOPS provider only when `secrets.sops.enabled` is `true`. Set it in
`contexts/<context-name>/values.yaml`. The root `windsor.yaml` does not hold this setting. Without it,
`sops.<key>` references fail with `No secrets provider handles the vault "sops".`

When a `secrets.yaml` or `secrets.yml` file fails to decrypt, Windsor refuses it with
`Windsor does not load the unencrypted secrets file <path>.` instead of the raw SOPS failure.
The likely cause is a plaintext file that was never encrypted. Encrypt it with `sops -e`. You can
keep the file name, or rename the file `secrets.enc.yaml` (or `secrets.enc.yml`).

Git tracks all four file names. You MUST encrypt `secrets.yaml` and `secrets.yml` with SOPS before
you commit them. Windsor refuses to load a plaintext file, but it does not stop a commit of one.
A context `.gitignore` from an older CLI can still list `secrets.yaml` and `secrets.yml`. Windsor
does not remove those lines, so git ignores the files in that context until you delete the lines.

- `secrets.yaml`/`secrets.yml` — must be SOPS-encrypted to load. Windsor refuses a plaintext file.
  Git tracks these files.
- `secrets.enc.yaml`/`secrets.enc.yml` — SOPS-encrypted; safe to commit.

## Terraform-scoped `.env`

`contexts/<context-name>/terraform/.env` is a second, narrower dotenv file
for variables that are only ever relevant to Terraform — most commonly
provider credentials read directly from the environment, like Hyper-V or
vSphere. Same format as the general `.env` above, including `secret(...)`
support.

The difference is *when* it loads. The general `.env` loads on every
`windsor env` / shell hook invocation; `terraform/.env` loads only when
Windsor is actually doing Terraform work — either the operator is `cd`'d
into a `terraform/<component>/` directory, or a command like `windsor up`
is running. A plain shell prompt elsewhere never touches it, so it never
pays secret-resolution cost for content that isn't relevant right now. Move
a variable here instead of the general `.env` once you notice it's
Terraform-only and secret-resolution heavy enough to matter for prompt
latency.

## See also

- [Windsor state directory](windsor-dir.md) — system-managed `.windsor/` layout
- [Blueprint reference](blueprint.md), [Configuration reference](configuration.md)
- [Metadata reference](metadata.md), [Signers reference](signers.md), [Testing reference](testing.md)
- [`init`](commands/init.md), [`set`](commands/set.md), [`get`](commands/get.md), [`bootstrap`](commands/bootstrap.md)
- [Global flags](global-flags.md)
