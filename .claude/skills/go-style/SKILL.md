---
name: go-style
description: Enforce Windsor Go file organization, documentation, and package structure conventions. Use when creating or editing any Go implementation, test, mock, or shim file.
---

# Windsor Go Style

## Apply when
- Editing any `*.go` file in this repository.
- Creating new package files.
- Refactoring file layout or comments.

## Package structure

Prefer four files per package (omit any that are not needed):

1. Implementation file (`<name>.go`)
2. Test file (`<name>_test.go`)
3. Mock implementation (`mock_<name>.go`)
4. Shims file (`shims.go`) for OS/runtime/system call abstraction

Never create arbitrary dump files (`misc.go`, `utils.go`, `helpers.go`). Name files by functional boundary.

## File organization

Use section dividers in this exact format:

```go
// =============================================================================
// [SECTION NAME]
// =============================================================================
```

**Implementation files** — sections in order, omit when empty:

1. Constants
2. Types
3. Interfaces
4. Constructor
5. Public Methods
6. Private Methods
7. Helpers

**Test files** — sections in order, omit when empty:

1. Test Setup
2. Test Constructor
3. Test Public Methods
4. Test Private Methods
5. Test Helpers

## Documentation style

Comments are Go doc comments. Write them as an open source developer does: direct, with technical
terms and contractions where they fit. Use "Note that" for a trap. Simplified Technical English
does not apply to comments.

Every implementation file starts with a comment that says what the file is for and what would catch
the reader out. It has no fixed opening, and a long block can have paragraphs:

```go
// macOS host networking for clusters that run in a VM. Sets up a route to the cluster network and a
// resolver entry for the cluster domain, and removes them on revert. Changes need sudo, so setup
// checks the current state first and skips anything that's already in place.
```

Every function and method, private ones too, has a comment above it:

- One block of 4 lines or fewer, with no empty `//` line. `task lint` checks the line count.
- It starts with the function name.
- It says what the function does, then what would catch the reader out.
- It does not walk through the steps. The code shows them.

```go
// ❌ Walks through the steps, and does not say what is surprising
// ConfigureDNS reads the domain and the DNS address from the configuration, checks the resolver
// file, creates the resolver directory, and then writes the resolver file.

// ✅ What it does, then what catches the reader out
// ConfigureDNS writes /etc/resolver/<domain> so macOS sends lookups for the cluster domain to the
// cluster's DNS server. It's a no-op if the file already has the right nameserver. Otherwise the
// file is overwritten, even if we didn't create it.
```

### Function limits

`task lint` checks these limits:

| Rule | Limit |
| --- | --- |
| Function length | 80 lines and 50 statements |
| Cognitive complexity | 30 |
| Parameters | 5, with `context.Context` first |
| Line length | 120 characters, formatted by `golines` |

Split a long function into private methods in the Private Methods section of the same file. A
function can stay over a limit with a `//nolint:<linter> // reason` comment, for example a
field-by-field `DeepCopy`.

`.golangci.yaml` excludes the packages that do not meet the rules yet. Do not add an entry.

### No planning or process artifacts in comments

A comment documents current behavior only. It never contains:

- **WIP or historical narrative** — "TODO: revisit after X ships," "previously did Y, now does Z,"
  fix-history explanations. The codebase is always "now"; history lives in git and PR descriptions,
  never in the source.
- **ADR, ticket, or issue references** — `// per ADR 0002` or `// see #3104` points at why a
  decision was made. That reason belongs in the commit or PR that made the change, not in the code.
  A reader six months from now needs to know what the function does, not which planning document
  justified it.
- **Phase or wave labels** — "Phase 2:", "Wave 1 cleanup:" — these are release-planning vocabulary,
  not descriptions of behavior, and go stale the moment the release ships.

## Comments in function bodies

A short comment in a function body is fine where the code needs one: a surprising branch, a safety
argument, or an ordering that matters.

```go
// No service to persist the route on, so settle for a live route.
if routeInKernel {

// Runs as root. tld is safe to use in the path because validateDomain rejects names like "..".
resolverFile := fmt.Sprintf("/etc/resolver/%s", tld)
```

Delete a comment that repeats the next line, or that points to another comment ("see X for the full
note"). If a function needs more than 4 lines above it, put the detail in a comment next to the code
that it explains.

### Long headers

Keep incident history, design alternatives, and "Note on X" tangents in the commit message.

Struct fields, constants, package-level variables, and type aliases get one line. The name and the
type carry most of the meaning, and the comment on the type carries the rest.

```go
// ❌ The field explains the model and its downstream use
// Backend names the terraform component that terminates the backend's
// component chain — the component whose apply provisions the remote-state
// store every other component will use. When set, this component plus every
// terraform component declared before it form that chain.
Backend string `yaml:"backend,omitempty"`

// ✅ One line
// Backend names the terraform component that terminates the backend's component chain.
Backend string `yaml:"backend,omitempty"`
```

## Construct errors with werror

Use `werror.New` for a problem that the user can fix, `werror.Wrap` to add context, and
`werror.Errorf` for other errors. Do not call `fmt.Errorf` or `errors.New` in a function body.
Sentinels stay as `var ErrX = errors.New(...)`.

## Shims and interfaces

Keep shims on a struct that a test can give to the constructor. Do not declare a package variable
with a function type outside test files. The consumer declares an interface, with 10 methods or
fewer.

## Error classification

**Detect error categories with `errors.As` / `errors.Is` against typed errors. Do not use `strings.Contains(err.Error(), ...)` to classify errors.**

Error text is part of the surface, not the contract. It varies between library versions, between providers (ghcr, ECR, ACR, GAR all phrase the "denied" case differently), and gets reshaped every time an upstream layer wraps it. Substring matching on those strings produces three failure modes that have already bitten this codebase:

1. **False negatives.** A new library version or a different provider returns a string your pattern list does not match, and an auth failure silently looks like a generic error to the caller.
2. **False positives.** Generic patterns like `"POST https://"` or `"blobs/uploads"` flag *any* push error as an auth error, even when the real cause is a network reset, a malformed manifest, or a 5xx from the registry.
3. **Pattern-list drift.** Each new failure mode adds another string to the list. The list grows. It is never audited. Some entries become dead code, others contradict each other.

The replacement is structural. Almost every Go library that produces categorized errors exposes them as typed errors — use those:

```go
// ❌ Sketchy substring matching
if strings.Contains(err.Error(), "UNAUTHORIZED") ||
    strings.Contains(err.Error(), "DENIED") ||
    strings.Contains(err.Error(), "POST https://") { // false positive: matches any push error
    // ...
}

// ✅ Typed check via errors.As — works through wrapping, version-stable
var tErr *transport.Error
if errors.As(err, &tErr) {
    if tErr.StatusCode == http.StatusUnauthorized || tErr.StatusCode == http.StatusForbidden {
        // ...
    }
    for _, d := range tErr.Errors {
        if d.Code == transport.UnauthorizedErrorCode || d.Code == transport.DeniedErrorCode {
            // ...
        }
    }
}
```

The same rule applies to sentinel errors (`errors.Is(err, io.EOF)`, `errors.Is(err, context.DeadlineExceeded)`), to typed wrappers (`*os.PathError`, `*net.OpError`), and to custom errors defined in this codebase.

### If a library does not expose a typed error

Define your own typed error at the boundary where the library result enters Windsor code, and wrap the raw error with `%w`. From that point on, every downstream check is `errors.As` / `errors.Is` against the typed wrapper — never substring matching on the original library text. Example:

```go
// At the package boundary that calls the external tool:
type ExitError struct { Code int; Err error }
func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

if exitErr, ok := raw.(*exec.ExitError); ok {
    return &ExitError{Code: exitErr.ExitCode(), Err: exitErr}
}
```

Downstream callers then do `errors.As(err, &*ExitError)` — no substring matching anywhere in the chain.

The rule has no fallback clause. If you find yourself reaching for `strings.Contains(err.Error(), ...)`, the fix is to add a typed wrapper at the boundary, not to add a substring pattern.

## Section header naming rule

Section headers must use the **generic category names** listed above — never the name of a specific method, type, or feature. For example:

- ✅ `// Test Public Methods`
- ❌ `// Test FluxStack Plan`
- ❌ `// Test PlanSummary`

All tests for public methods belong under a single `// Test Public Methods` header, regardless of how many distinct methods are covered. Do not create one header per method.

## Editing checklist

- Section headers are valid, in required order, and use generic category names only.
- Every function has a comment of 4 lines or fewer, in one block, that starts with its name.
- No function comment walks through the steps of the code.
- No comment cites an ADR, ticket/issue number, WIP marker, phase/wave label, or "previously
  X now Y" narrative — it describes current behavior only.
- `task lint` passes.
- Naming is consistent with existing package terminology.
- No dump files introduced.
- No `strings.Contains(err.Error(), ...)` (or equivalent) for error classification. Use `errors.As` / `errors.Is` against typed errors; if a library lacks one, define a typed wrapper at the boundary.
