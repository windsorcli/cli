---
title: "windsor approve"
description: "Approve a held run of the blueprint controller."
---

```sh
windsor approve <run>
```

Show why the blueprint controller holds a run, ask you to confirm, and approve the plan that you saw. This command is experimental and needs the blueprint controller in the cluster. It needs a terminal. It approves nothing when the plan or its holds change before you answer.

## Examples

```sh
# Review and approve the held run prod-7k2fd
windsor approve prod-7k2fd
```

## See also

- [`show status`](show-status.md), [`apply`](apply.md)
- Source: [cmd/approve.go](https://github.com/windsorcli/cli/blob/main/cmd/approve.go)
