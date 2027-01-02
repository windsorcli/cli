# Windsor CLI — Claude Code Context

Skills are defined in `.claude/skills/` and are discovered automatically by Claude Code, Cursor, and other adopting tools.

## Non-negotiable rules

1. **Code comments** — write Go doc comments, as an open source developer does. Every function and method, private ones too, has a comment above it:
   - One block of 4 lines or fewer, with no empty `//` line. It starts with the function name.
   - Say what the function does, then what would catch the reader out. Do not walk through the steps.
   - A short comment in a function body is fine where the code needs one.
   - Be direct. Technical terms and contractions are fine. Simplified Technical English does not apply to comments.

2. **Writing style** — write all other prose (docs, CLI help text, error messages, commit and PR text) in Simplified Technical English (ASD-STE100):
   - One instruction per sentence. Max 20 words for an instruction, 25 for a description.
   - Active voice. Name the actor.
   - Plain, consistent words. One word per meaning. No jargon, no idioms.
   - Noun clusters of 3 words or fewer.
   - One topic per paragraph, max 6 sentences.
   - Use a vertical list for a sequence, a set of conditions, or an enumeration.

3. **Go testing** — use standard `go test` only. No `testify`. Follow `test-engineer` for test design and structure.

4. **Style and organization** — follow STYLE.md and `go-style` for section headers, file layout, and naming. `task lint` must pass.

5. **Architecture boundaries** — follow `architecture` for cmd/runtime/evaluator/secrets/provisioner/composer ownership. Do not cross layer boundaries.

6. **Large cross-cutting work** — follow `large-pr` for phased implementation and change-map reporting.

7. **Security and pre-commit review** — run `/review-pr` before every commit; it runs `task scan`, `go vet`, and six parallel bug passes automatically. For a PR-level or cross-repo review instead, use the generic `code-review` skill.

8. **Integration tests** — every new CLI command or flag requires an integration test. Follow `integration-tests`.

9. **PRs** — use `create-pr` to push and open/update a PR, and `address-pr-feedback` to work through review comments and CI failures one finding at a time.

## Key commands

```
task test:all          # full unit + integration suite
task test:integration  # integration tests only
task lint              # lint rules, source rules, and coverage floors
task scan              # gosec security scan
task build             # build for current platform
```
