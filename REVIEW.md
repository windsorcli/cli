# Review rules

The `windsor` CLI runs Terraform and Flux on live environments, and it handles their credentials. The blueprint schema and the flags are public contracts.

## Report as important

Layer boundaries:

- `cmd/` has domain logic. It MUST only parse flags, call `pkg/`, and print results.
- A change adds code outside `pkg/provisioner` that runs `terraform init`, `plan`, `apply`, or `destroy`, or that changes a cluster. `pkg/runtime/terraform/outputs.go` already runs `init` to read outputs.
- `pkg/runtime/evaluator` branches on a provider or a platform.
- `api/v1alpha1` has workflow logic or policy of the code that uses its types.

Secrets:

- Output, a log line, or an error can show a value that a schema marks `sensitive: true`, or that a secrets provider returned. Look at `windsor show`, `windsor explain`, plan output, and verbose mode.
- A secret goes into a process argument, a file that other users can read, or a file that Git tracks.

Flags and commands:

- A change removes or renames a command or a flag, or changes a default, an exit code, or JSON output.
- A new command or flag has no test in `integration/`.

Blueprint and config schema:

- A field of an `api/v1alpha1` struct is not in the matching schema in `pkg/runtime/config/schemas/artifacts/`. The generated reference page then omits the field.
- A new config key that the CLI reads is not in `api/config/v1alpha2/schema.yaml`. The config validator loads that schema.
- A change removes or renames a field, or makes the schema reject a file that it accepted before.

## Report as a nit

- A schema field or a flag has no description.
- A hand-written page in `docs/reference/`, such as `contexts.md`, does not match the code.

## Do not report

- Format that `task fmt:check` checks.
- A guard that is missing from `claude-code-review.yaml`, such as a job condition or a credential scan. The shared workflow that it calls sets the job conditions, permissions, concurrency, and scan. This applies only when the PR keeps its `uses:` line, triggers, permissions, and secrets.
- A generated page in `docs/reference/` that is out of date. CI checks it.
- A retired YAML field that the CLI ignores with no warning. This is a decision.
