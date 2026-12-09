---
name: address-pr-feedback
description: Walk through review comments and failed CI checks on the current branch's PR, propose a fix per finding, and commit it. One commit per finding, then push without asking. Use when the user says "address PR feedback", "fix the PR comments", "go through the review", or after a `gh pr checks` shows failures and the author wants to work through them one at a time. Pairs with create-pr (outgoing) and review-pr (pre-commit).
disable-model-invocation: true
---

# Address PR Feedback

Walk the current branch's PR comments + failed CI checks one finding at a
time. For each finding: discuss the bug, propose a fix, make the edits,
run local gates, and commit. Commit and push without asking, then run
`gh pr ready` when done.

This is the inbound counterpart to `create-pr`. Once findings are
addressed, push and report.

## Apply when
- The user says "address PR feedback", "fix the PR comments", "go
  through the review", or "fix the CI failures."
- The current branch has an open PR (`gh pr view` returns a PR).
- Either: review comments exist (`gh api .../pulls/<n>/comments`), CI
  checks are failing (`gh pr checks` non-zero), or both.

## Do not apply when
- The branch has no open PR — direct the user to `create-pr` first.
- The PR is on `main` directly — refuse; this skill operates on feature
  branches.
- The author wants a single squashed commit covering all findings —
  this skill specifically does one-commit-per-finding for review
  granularity. Override by skipping the skill.

## Inputs to gather

Run these in parallel at the start. Cache the results — re-fetching
between findings is unnecessary unless the author pushed in the
meantime.

```bash
# Branch and PR identity.
BRANCH="$(git rev-parse --abbrev-ref HEAD)"
PR_NUM="$(gh pr view --json number --jq .number 2>/dev/null)"
REPO="$(gh repo view --json nameWithOwner --jq .nameWithOwner)"

# Review comments (line-anchored; what reviewers wrote inline).
gh api "repos/$REPO/pulls/$PR_NUM/comments" \
    --jq '.[] | {file: .path, line: (.line // .original_line), body: .body, author: .user.login, in_reply_to: .in_reply_to_id, id: .id}'

# Top-level PR comments (general discussion, less common but worth checking).
gh api "repos/$REPO/issues/$PR_NUM/comments" \
    --jq '.[] | {body: .body, author: .user.login, id: .id}'

# CI checks. Failing rows are the second target.
gh pr checks "$PR_NUM"
```

If `gh` returns `HTTP 401`, the operator has a stale `GITHUB_TOKEN` env
var overriding the keychain. Prepend `unset GITHUB_TOKEN` to the failing
command and retry — same workaround as `create-pr` documents.

## Triage step

Before walking findings, **enumerate them in a numbered list to the
author** with file:line, severity (if the comment carries one), and a
one-line summary. Ask the author to confirm the order and call out any
findings they want to skip or defer.

Group rules:
- **Order by severity then file**: critical first, medium next, low
  last; within a tier sort by file path so changes to the same file
  cluster.
- **De-duplicate**: if two reviewers flagged the same line, treat as
  one finding.
- **Pre-existing convention** findings (e.g., "Create leaks resource on
  state.Set failure" — same pattern in vswitch / vhd / image_file) get
  flagged in the triage list with a "**Reject?**" suggestion. Don't
  silently skip them; the author decides.

The author's confirmation kicks off the per-finding loop.

## Per-finding loop

For each finding the author confirms, run this exact sequence:

1. **Re-state the finding.** Include file:line, severity, and the
   reviewer's prose verbatim (or a faithful summary if it's long).
   Cite the diff hunk if the comment is line-anchored.

2. **Confirm the bug.** Trace the code path, reason about whether the
   reviewer is correct, and *say so explicitly* — agree, disagree, or
   "agree on the symptom, disagree on the proposed fix". This is the
   "confirm" step from the manual `confirm and fix` pattern.

3. **Propose the fix.** Brief: 2-4 sentences naming the file(s) and
   the shape of the change. If two paths are reasonable (e.g.,
   "document only" vs "code fix"), present both with a recommendation.
   The author picks before any code is written.

4. **Make the edits.** Use `Edit` / `Write` tools as appropriate.
   Match the project's existing patterns (look at neighboring
   resources/scripts for precedent — the provider has 4+ resources
   with consistent shapes by now).

5. **Run local gates** narrowed to the changed area:
   - `go test ./internal/path/touched/...` if Go code changed
   - `pwsh -Command "Invoke-Pester -Path internal/scripts/touched -Output Minimal"` if PS changed
   - `task --force fmt:check && task --force lint` if anything Go-side
     changed
   - `task --force lint:ps` if PS changed
   Report each result inline. If anything's red, fix it before
   continuing — never commit a broken state.

6. **Commit the change** without asking. `git add` the specific files
   (no `git add -A`, no `git add .`). Run the `review-pr` checks
   (`.claude/skills/review-pr/SKILL.md`) on the staged diff, and fix
   any bug they find. Then commit with a Conventional Commits
   message (same rules as `create-pr` titles). One commit per finding
   unless the author asks to squash. Match the project's existing
   commit-message voice (sample `git log main --pretty=format:%s |
   head -10`). Do not add a `Co-Authored-By` trailer.

## Failed CI checks

CI failures are findings too, just with a different source. Treat each
failing job as one finding with the same loop above:

1. **Re-state** with the job name and the URL from `gh pr checks`.
2. **Diagnose**: fetch the job's log via `gh run view --log-failed
   <run-id>` (the run-id is the rightmost column of `gh pr checks`).
   Show the relevant lines (not the whole log).
3. **Propose a fix** — usually a one- or two-file change.
4. **Make the edits**, **run gates**, **commit**.

If a CI failure is genuinely transient (flaky test, runner OOM not
caused by the change), say why and push an empty `chore: re-trigger CI`
commit.

## After the loop

Once every confirmed finding is either committed or explicitly
deferred:

1. **Show the commit list** added during this session: `git log
   origin/$BRANCH..HEAD --oneline` (commits not yet pushed).
2. **Run a final full-repo sweep** as a belt-and-braces check:
   `go test ./... && task --force fmt:check && task --force lint`.
   Report each result. Fix any failure before you push.
3. **Push** without asking: `git push origin $BRANCH`. Then take a
   `gh pr checks --watch=0` snapshot to confirm CI is starting.
4. **Run `gh pr ready`** without asking if the PR is a draft and every
   finding is fixed or the author chose to skip it. Print the PR URL.
5. **Summarize the session**: which findings were committed (with
   commit hashes), which were rejected/deferred, and any follow-ups
   that came up.

## What NOT to do

- **Don't `git add -A` / `git add .`** — only `git add <specific
  files>`. Stray files outside the finding's scope leak into the
  commit otherwise.
- **Don't squash findings into one commit** unless the author asks —
  one commit per finding is the contract.
- **Don't merge the PR or push to `main`** unless the author
  explicitly asked.
- **Don't run destructive git operations** (force-push, reset --hard,
  branch -D) unless the author explicitly asked.
- **Don't ignore a finding silently.** If the author wants to skip
  one, they say so explicitly; mark it deferred in the final summary.
- **Don't fix beyond the finding's scope.** A drive-by formatting
  change in an unrelated file leaks into the commit and obscures the
  review intent.
- **Don't generate the PR description or comments** — that's
  `create-pr`'s job. This skill works inside an existing PR.

## Tone

Use the same calm, prose-first voice the project's other skills use.
Direct, honest about disagreement (the `confirm` step matters most
when you genuinely think the reviewer is wrong), and concise — the
author is reading this in the middle of a review cycle, not consuming
it as documentation.

When you reject a finding, say so plainly with the reasoning. The
author is empowered to override your reject, but they can't override
what you didn't surface.
