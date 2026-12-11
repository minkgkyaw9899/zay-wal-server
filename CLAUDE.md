# ZayWal Server

@AGENTS.md
@CONSTITUTION.md

## Workflow
1. Pull `../zaywal-docs`, read the feature `intent.md` and `spec.md`, cite the docs commit SHA in the plan.
2. Plan mode first. The plan lives in `docs/plans/<feature>.md`. No code before the owner approves it. If the work departs from the plan, update the plan in the same change.
3. Bug fix: failing test first, then the fix. The fix must not edit the test.
4. Tests cite the acceptance scenario number in the name (`TestA3_...`).
5. Before saying done, paste the real tail of `go build ./...`, `go vet ./...`, `gofmt -l .`, `go test ./...`, and say what was not run.
6. Run the `verifier` and `security-reviewer` agents before reporting done. Both are report-only.
7. Do not commit, push or `git init` without being asked.

## Subagents
At most 5 in total per job, only when they save real effort. The agent that wrote the code never approves it.

## Mistake log
Add a line here the second time Claude makes the same mistake (then move it to AGENTS.md if it applies to other tools).
- (none yet)
