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

This project runs on four skill sets: Pocock (`mattpocock-skills:`), gstack (no prefix), pstack (`pstack:`), and `llm-wiki`.

**Claude: use these skills on your own as you work. Don't wait to be asked.** When a situation below comes up, call the skill with the Skill tool and follow it. Use judgment: skip a skill when the task is trivial (a typo, a one-line rename), and don't call more than one skill for the same job. Say in one line which skill you're using and why. Committing, pushing, opening PRs, and anything else this file's rules restrict still require the user's go-ahead.

### While building
| When this happens | Use |
|---|---|
| The request is vague, big, or has unstated decisions | `mattpocock-skills:grilling` (+ `mattpocock-skills:domain-modeling` if new terms or decisions come up) |
| You can't tell what problem is actually being solved | `pstack:reframe` |
| A feature needs a plan before code | `plan-eng-review` (+ `plan-ceo-review` when scope is in question) → `mattpocock-skills:to-spec` → `mattpocock-skills:to-tickets` for multi-PR work |
| Any non-trivial implementation task | `pstack:poteto-mode` (it picks a playbook and pulls in its own sub-skills) |
| About to define an interface across modules | `pstack:architect`, using `mattpocock-skills:codebase-design` vocabulary |
| Something is broken, failing, or slow | `mattpocock-skills:diagnosing-bugs`, then fix test-first with `mattpocock-skills:tdd` |
| A design question is cheaper to answer by building something | `mattpocock-skills:prototype` |
| You need to understand unfamiliar code | `pstack:how`; for the history behind it, `pstack:why` |
| A small-looking change touches shared code | `pstack:blast-radius` before editing |
| Before calling work done or handing back a diff | `review`; for high-stakes changes (auth, data, money, concurrency), also `pstack:interrogate` |
| The change affects running behavior | `qa` to exercise it for real |
| The code you're touching has shallow modules or tangled seams | `mattpocock-skills:improve-codebase-architecture` (limit it to what you're touching) |
| Tests you touch look redundant or test implementation details | `test-audit` (report only) |
| The user corrects the same mistake twice | `pstack:correct`, and encode the fix in code, types, lint, or tests |
| Writing a PR body, docs, or README | `mattpocock-skills:pr` / `pstack:technical-writing`, then `pstack:unslop` |
| The user asks to ship | `gstack-ship`, then `document-release` |
| Working near protected areas (see Project rules) | `careful`, `freeze <dir>` |

### Knowledge (llm-wiki: `docs/wiki/`)
Keep the wiki current as a side effect of the work, not as a separate chore:
- A new ADR, research doc (`mattpocock-skills:research`), design doc, resolved tricky bug, or shipped feature: **ingest** it into the wiki, update `index.md`, and append to `log.md`.
- Before researching something: **query** the wiki first. File useful answers back as pages.
- When ingesting turns up a contradiction or a stale page: fix it then (**lint** in passing).
- Terms in `GLOSSARY.md` are canonical: use them in code names, the wiki, and PRs.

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
