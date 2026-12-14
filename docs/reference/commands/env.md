---
title: "windsor env"
description: "Print shell commands to export project env vars."
---

```sh
windsor env [flags]
```

Print shell commands that export the project's environment variables.
Source the output of 'windsor env --export', or rely on 'windsor hook' to do this automatically when you
cd into a project.

The variables include AWS, Kubernetes, Docker, Talos, and Terraform credentials
and config paths derived from the current context.

## Flags

| Flag | Default | Description |
|------|---------|-------------|
| `--decrypt` | `false` | Decrypt secrets before exporting env vars. |
| `--export` | `false` | Print export commands for the current shell instead of NAME=value lines. Use it with eval, or on PowerShell with Invoke-Expression. |
| `--hook` | `false` | Non-fatal mode: exit 0 on errors so a misconfigured project never breaks the prompt. On an error, print one line to stderr that names the error. Print the line again only when it changes. Print nothing in an untrusted directory or a global context. The shell hook installed by 'windsor hook' invokes 'windsor env --decrypt --hook' automatically. |
| `--shell` | `""` | Print setenv commands for the given shell instead of POSIX export commands. Only tcsh is supported. |

## Examples

```sh
# Source env vars manually
eval "$(windsor env --export)"

# PowerShell
windsor env --export | Out-String | Invoke-Expression

# Same, with secrets decrypted (1Password / SOPS)
eval "$(windsor env --decrypt --export)"

# Export the variables to child processes (bash, zsh, fish; PowerShell on Windows)
eval "$(windsor env --export)"

# Show the NAME=value pairs
windsor env

# tcsh
eval "`windsor env --shell tcsh`"
```

## See also

- [`hook`](hook.md), [`exec`](exec.md)
- Source: [cmd/env.go](https://github.com/windsorcli/cli/blob/main/cmd/env.go)
