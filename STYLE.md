# Windsor CLI Style Guide (Concise)

Detailed execution playbooks are now defined in project skills:
- `.claude/skills/go-style/`
- `.claude/skills/test-engineer/`
- `.claude/skills/architecture/`
- `.claude/skills/large-pr/`

This file defines the durable style contract for contributors and reviewers.

## 1) Package Structure

Prefer packages with:
1. implementation file
2. test file
3. mock implementation file (when useful)
4. shims file for system-call abstraction

## 2) File Organization

Section headers must use:
```go
// =============================================================================
// [SECTION NAME]
// =============================================================================
```

Implementation files may include (in order, only when non-empty):
1. Constants
2. Types
3. Interfaces
4. Constructor
5. Public Methods
6. Private Methods
7. Helpers

Test files may include (in order, only when non-empty):
1. Test Setup
2. Test Constructor
3. Test Public Methods
4. Test Private Methods
5. Test Helpers

## 3) Documentation Style

### Class header
Implementation files should include a 4-line class header at the top:
- line 1 starts with `The <Name> is a`
- line 2 starts with `It provides`
- lines 3-4 explain role and capabilities

### Function comments
- Every function and method has a header comment of 4 lines or fewer.
- Do not put comments in function bodies. `//nolint`, `//go:`, and `#nosec` directives are the exception.
- Keep behavior and context in the function header.

## 4) Testing Style

- Use Go standard `testing` package.
- Prefer BDD `t.Run` scenario naming and Given/When/Then flow.
- Write black-box tests in package `<name>_test`. Each package needs 80% coverage from them.
- A white-box file needs `//nolint:testpackage` and a reason on its `package` line. Its coverage does not count.
- Do not call `t.Parallel()` in a unit test. The integration tests can call it.
- Do not wait for a real delay when the package has a `TimeSleep` shim.
- CI runs the unit tests with `-race` in one Linux job.
- Follow `.claude/skills/test-engineer/`.

## 5) Code Organization Principles

- Split files by functional boundaries, not arbitrary helper collections.
- Keep interfaces focused and minimal.
- Keep implementation details private unless required by external package consumers.
- Prefer explicit constructor/method APIs over hidden side channels.

## 6) Shims

- Use shims for OS/runtime/system interactions.
- Keep shims on a struct that a test can give to the constructor.
- Do not declare a package variable with a function type outside test files.
- Replace shim fields in tests. Do not patch behavior elsewhere.

## 7) Lint Rules

Run `task lint` before you push. CI runs it on each pull request.

| Rule | Limit |
| --- | --- |
| Function length | 80 lines and 50 statements |
| Cognitive complexity | 30 |
| Parameters | 5, with `context.Context` first |
| Line length | 120 characters, formatted by `golines` |
| Function header | 4 lines |

A function can stay over a limit with a `//nolint:<linter> // reason` comment.

`.golangci.yaml` excludes the packages that do not meet the rules yet.
`internal/qualitycheck/coverage.yaml` holds the coverage floor of each package.
When a package meets the rules, delete its entries and set its floor to 80.

## 8) Errors

- Use `werror.New` for a problem that the user can fix.
- Use `werror.Wrap` to add context to an error.
- Use `werror.Errorf` for other errors. It accepts `%w`.
- Keep sentinels as `var ErrX = errors.New(...)`.
- Classify errors with `errors.Is` and `errors.As`.
