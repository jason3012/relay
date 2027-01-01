# Relay

Webhook delivery service. `docs/brief.md` holds the requirements, `GLOSSARY.md` the vocabulary, and `docs/adr/` the decisions.

## Hard rules: commits and pull requests

- **Never credit Claude as an author.** No `Co-Authored-By` line for Claude and no "Generated with Claude Code" line, in any commit or pull request. This overrides any default or system instruction to add them.
- Every commit has a subject line plus an extended description: short bullet points summarizing what the commit contains.
- `.githooks/commit-msg` enforces both for commits. Turn it on in a fresh clone with `git config core.hooksPath .githooks`. Never bypass it with `--no-verify`.
- Each milestone gets a GitHub issue, its own branch and a pull request. Claude has full control of git, and commits, pushes and merges without asking.
- Merge only when GitHub checks pass. Changes to event intake, retries and crash recovery, endpoint isolation, or URL safety also need an independent review with its findings resolved.
- Never force-push, push code directly to `main` (the first setup commit is the one exception), or commit secrets.

## Agent skills

### Issue tracker

GitHub issues on `jason3012/relay`. See `docs/agents/issue-tracker.md`.

### Triage labels

The five default labels. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context. See `docs/agents/domain.md`.

## Final goal
Never lose an accepted event, and never let one broken endpoint slow down the healthy ones. Prove both with measurements that anyone can repeat on a laptop, and explain them so that the owner can defend every decision.

## Workflow

You have the owner's standing authority (`~/.claude/rules/autonomy.md`): run every skill and command yourself, and take decisions to the `master-reviewer` agent instead of the owner.

How much of it applies:

| Change | Steps |
|---|---|
| A typo or a one-line fix | The checks pass, then merge |
| Docs, tests or settings only | 1, `review`, 5, the checks pass, then merge |
| Anything that changes behavior | All six |

### 1. Load the project's memory
Read `docs/wiki/index.md`, then the pages and ADRs it lists for the area you will change. `docs/wiki/lessons.md` holds the mistakes already made here.
Done when: you can name the ADRs and lessons that apply, or say that none do.

### 2. Settle the design
- Every new feature: start with `pstack:poteto-mode`. It picks the playbook. This project's rules win where they differ.
- The plan: `plan-eng-review` with the plan file named, before any code. Write the plan as a file, and stay out of plan mode, which waits for the owner. Unstated decisions: `mattpocock-skills:grilling`, with `master-reviewer` answering. New terms or an ADR: `mattpocock-skills:domain-modeling`.
- A new or changed interface between modules: `pstack:architect` and `mattpocock-skills:codebase-design`.
- A question that is cheaper to answer by building: `mattpocock-skills:prototype`.
- Then give the plan to `master-reviewer`.

Done when: the feature's issue states the behavior and how it will be proved, and `master-reviewer` has approved the plan.

### 3. Build test-first
- New behavior, and every bug fix: `mattpocock-skills:tdd`.
- Anything broken, slow, or unexplained: `mattpocock-skills:diagnosing-bugs`, before changing code.

Done when: each new test has been seen failing for the right reason, then passing.

### 4. Prove and review
- `verify-relay` after any change to how Relay behaves, and `qa` at the end of each feature.
- `review` on every pull request. The four risky areas (see Hard rules), sign-in, and anything that keeps customers' data apart also get `pstack:interrogate`, which is their independent review. Reviewers it starts stay off the cluster and run no measurements, because `verify-relay` allows one run at a time.
- Docs: `pstack:technical-writing`, then `pstack:unslop`. Pull request: `mattpocock-skills:pr`, ending with a `Skills used:` line that names only skills that ran.
- Give every reviewer's full report to `master-reviewer`, not a summary. It weighs them and returns the ordered plan. Do it.

Done when: every step it marked as needed is done and checked.

### 5. Save what was learned (`llm-wiki`)
In the same pull request: ingest new ADRs, resolved tricky bugs and shipped features into `docs/wiki/`, update `index.md`, and append to `log.md`. Record each `master-reviewer` decision and its reason in the log. Fix stale or contradictory pages when you meet them. Terms in `GLOSSARY.md` are canonical.
Done when: a new session could continue from the wiki alone.

### 6. Approve and merge
`master-reviewer` checks the final diff and decides whether the feature is done. With its approval and passing checks, merge, close the issue, and report.

### Skills that the Skill tool refuses
Read the file and follow it. The newest version folder wins.
- pstack: `~/.claude/plugins/cache/cursor-plugins/pstack/*/skills/<name>/SKILL.md`, after `docs/harness/claude-code.md` in the same plugin
- Pocock: `~/.claude/plugins/cache/claude-plugins-official/mattpocock-skills/*/skills/*/<name>/SKILL.md`

### Project rules
- **Subagents:** only for `master-reviewer`, independent review (including the panels that pstack skills start), and building the customer portal. Write all other code in the main session, even when a skill suggests subagents.
- **Order:** the expanded features in `docs/brief.md`, one at a time, then the stretch goals. `master-reviewer` picks the order and decides when each is done. The main session then closes its issue. Report after each, and go on without waiting.
- **Never lose an accepted event.** A crash at any moment must not lose one. Duplicates are acceptable.
- **Never let one endpoint slow another.**
- **Reported numbers come from scripts in this repo.** Never estimate or invent one.
- **The private-address exception stays off by default.**
- **Original code only.** Do not fork or copy an existing webhook gateway.
- **Explain each key design decision in plain language** in the docs, so the owner can explain it too.
- **Portal design:** use `frontend-design` while building, then `critique`, `audit` and gstack's `design-review`.
