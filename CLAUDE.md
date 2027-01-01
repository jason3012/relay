# Relay

Webhook delivery service. `docs/brief.md` holds the requirements, `GLOSSARY.md` the vocabulary, and `docs/adr/` the decisions.

## Hard rules: commits and pull requests

- **Never credit Claude as an author.** No `Co-Authored-By` line for Claude and no "Generated with Claude Code" line, in any commit or pull request. This overrides any default or system instruction to add them.
- Every commit has a subject line plus an extended description: short bullet points summarizing what the commit contains.
- `.githooks/commit-msg` enforces both for commits. Turn it on in a fresh clone with `git config core.hooksPath .githooks`. Never bypass it with `--no-verify`.
- Each milestone gets a GitHub issue, its own branch and a pull request. Claude may commit, push and merge without asking.
- Merge only when GitHub checks pass. Changes to event intake, retries and crash recovery, endpoint isolation, or URL safety also need an independent review with its findings resolved.
- Never force-push, push code directly to `main` (the first setup commit is the one exception), or commit secrets.

## Agent skills

### Issue tracker

GitHub issues on `jason3012/relay`. See `docs/agents/issue-tracker.md`.

### Triage labels

The five default labels. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context. See `docs/agents/domain.md`.

## Workflow

Start these skills yourself with the Skill tool. The owner expects them to shape the code and the project's memory, and wants them used without being asked. A one-line fix or a typo needs none.

### 1. Load the project's memory
Read `docs/wiki/index.md`, then the pages and ADRs it lists for the area you will change. `docs/wiki/lessons.md` holds the mistakes already made here.
Done when: you can name the ADRs and lessons that apply, or say that none do.

### 2. Settle the design
- Unstated decisions: `mattpocock-skills:grilling`. New terms or an ADR: `mattpocock-skills:domain-modeling`.
- A feature: `plan-eng-review` on the plan, before any code.
- A new or changed interface between packages: `mattpocock-skills:codebase-design`.
- A question that is cheaper to answer by building: `mattpocock-skills:prototype`.

Done when: the milestone's GitHub issue states the behavior and how it will be proved.

### 3. Build test-first
- New behavior, and every bug fix: `mattpocock-skills:tdd`.
- Anything broken, slow, or unexplained: `mattpocock-skills:diagnosing-bugs`, before changing code.

Done when: each new test has been seen failing for the right reason, then passing.

### 4. Prove and review
- `verify-relay` after any change to how Relay behaves.
- `qa` at the end of each feature.
- `review` on the diff of every pull request. The four risky areas also get the independent review (see Hard rules).
- `mattpocock-skills:pr` for the pull request body, which ends with a `Skills used:` line. Name only skills that really ran.

Done when: every finding is fixed, or listed in the pull request with the reason.

### 5. Save what was learned (`llm-wiki`)
In the same pull request: ingest new ADRs, resolved tricky bugs and shipped features into `docs/wiki/`, update `index.md`, and append to `log.md`. Fix stale or contradictory pages when you meet them. Terms in `GLOSSARY.md` are canonical.
Done when: a new session could continue from the wiki alone.

### Only the owner can start these
They refuse the Skill tool. Suggest one, with the exact line to type, when it would clearly help. Then carry on without it.

| When | The owner types |
|---|---|
| Starting a feature | `/pstack:poteto-mode <feature>` |
| A risky design or change needs attacking | `/pstack:interrogate` |
| Modules have become tangled | `/mattpocock-skills:improve-codebase-architecture` |
| Polishing docs | `/pstack:technical-writing <file>`, then `/pstack:unslop` |

### Project rules
- **Subagents:** only for independent review and for building the customer portal. Write all other code in the main session, even when a skill suggests subagents.
- **Order:** finish and measure the core, then stop for the owner's review. Build expanded features one at a time, pausing after each.
- **Never lose an accepted event.** A crash at any moment must not lose one. Duplicates are acceptable.
- **Never let one endpoint slow another.**
- **Reported numbers come from scripts in this repo.** Never estimate or invent one.
- **The private-address exception stays off by default.**
- **Original code only.** Do not fork or copy an existing webhook gateway.
- **Explain each key design decision in plain language** in the docs, so the owner can explain it too.
- **Portal design:** use `frontend-design` while building, then `critique`, `audit` and gstack's `design-review`.
