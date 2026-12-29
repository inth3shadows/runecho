# Changelog

All notable changes to RunEcho are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

The build version is the single source of truth in `internal/version`, stamped at
install time from `git describe --tags` (see `install.sh`).

> **Note on pre-0.5.0 tags.** The tags `v0.1.1`–`v0.4.0` are non-monotonic with
> commit history (e.g. `v0.1.1` is a newer commit than `v0.4.0`) and predate
> changelog tracking — see [#51](https://github.com/inth3shadows/runecho/issues/51).
> `v0.5.0` is the first changelog-tracked, monotonic release. The older tags are
> left in place as history; `git describe` resolves to the nearest newer tag, so
> they no longer affect the reported version.

## [Unreleased]

## [0.92.0] — 2026-12-29

### Changed
- parser: upgrade gotreesitter to 0.59.0 (#597)

## [0.91.16] — 2026-12-29

### Changed
- fix(parser): read reserved words as JSX attribute names (#596)

## [0.91.15] — 2026-12-29

### Changed
- fix(parser): keep body hashes for shell files read by the fallback scan (#594)

## [0.91.14] — 2026-12-29

### Changed
- fix(snapshot): refresh stored symbols when only the parser changed (#480) (#593)

## [0.91.13] — 2026-12-27

### Changed
- perf(snapshot): store what each distinct file contains once (#591)

## [0.91.12] — 2026-12-27

### Changed
- feat(mcp): keep runecho-mcp useful while the store is upgraded (#590)

## [0.91.11] — 2026-12-27

### Changed
- feat(store): run large store upgrades only from the hourly job or a command (#589)

## [0.91.10] — 2026-12-24

### Changed
- feat(repo): let a reindex of a large repo finish (#588)

## [0.91.9] — 2026-12-24

### Changed
- fix(install): build under a stray .git, and have doctor report failed updates (#587)

## [0.91.8] — 2026-12-23

### Changed
- feat(guard): build a worktree's first index outside the edit hook (#586)

## [0.91.7] — 2026-12-23

### Changed
- perf(snapshot): write only changed files to the store after an edit (#585)

## [0.91.6] — 2026-12-23

### Changed
- feat(guard): record which step a timed-out index refresh was in (#584)

## [0.91.5] — 2026-12-23

### Changed
- fix(guard): accept TypeScript and browser platform globals (#583)

## [0.91.4] — 2026-12-03

### Changed
- fix(mcp): find _meta without decoding the rest of params (#577)

## [0.91.3] — 2026-12-03

### Changed
- test(mcp): fail cleanly on a malformed reference frame (#576)

## [0.91.2] — 2026-12-03

### Changed
- feat(mcp): serve MCP 2026-07-28 requests alongside the 2025 handshake (#574)

## [0.91.1] — 2026-11-18

### Changed
- ci: add security scan and fix workflow findings (#569)

## [0.91.0] — 2026-11-12

### Changed
- guard: treat TS interface, declare and abstract signatures as declarations (#475) (#563)

## [0.90.0] — 2026-11-12

### Changed
- guard: abstain on Python star imports with unknown exports (#477) (#564)

## [0.89.0] — 2026-11-12

### Changed
- guard: bind Go type parameters; abstain on bare names in dot-import files (#474) (#562)

## [0.88.4] — 2026-11-12

### Changed
- test(guard): bound the nested-paren scan absolutely, not by a ratio (#561)

## [0.88.3] — 2026-11-06

### Changed
- logs: rotate reindex.log, and summarise missing-root enrollments (#554) (#557)

## [0.88.2] — 2026-11-06

### Changed
- doctor: report a periodic job that is installed but not running (#553) (#555)

## [0.88.1] — 2026-11-06

### Changed
- ir: write a self-ignoring .ai/.gitignore when saving the IR (#550) (#551)

## [0.88.0] — 2026-10-30

### Changed
- guard: deny by default under Cursor, which does not enforce ask (#543) (#544)

## [0.87.0] — 2026-10-28

### Changed
- guard: RUNECHO_GUARD_POSTURE=deny blocks instead of asking (#528) (#540)

## [0.86.0] — 2026-10-28

### Changed
- guard: a Write into a directory that doesn't exist yet is checked (#472) (#538)

## [0.85.4] — 2026-10-28

### Changed
- guardstats: an adopted sibling's "defined at ask time" walks mainline's first-parent chain (#494) (#536)

## [0.85.3] — 2026-10-28

### Changed
- guardstats: one duplicate-fire collapse for all three reports (#493) (#534)

## [0.85.2] — 2026-10-28

### Changed
- declog: stamp a hashed tool_use_id as `call` on every hook record (#467 step 1) (#533)

## [0.85.1] — 2026-10-28

### Changed
- declog: record which model made the edit; fpaudit splits verdicts by model (#529) (#531)

## [0.85.0] — 2026-10-22

### Changed
- guard: pre-commit judges the staged content, not the working tree (#524) (#526)

## [0.84.0] — 2026-10-22

### Changed
- guard: selector continuation follow-ups — seeded, same-line, JS, dropped-import (#522) (#523)

## [0.83.0] — 2026-10-22

### Changed
- guard(go): a call that starts the line after a trailing '.' is a selector (#519) (#521)

## [0.82.0] — 2026-10-22

### Changed
- guard: seed MultiEdit blocks from the edits applied in order (#517) (#518)

## [0.81.0] — 2026-10-21

### Changed
- guard(go): seed block state from the file at each hunk start (#514) (#515)

## [0.80.0] — 2026-10-21

### Changed
- guard(go): a names-only spec in a const block repeats the one above (#506 item 4) (#512)

## [0.79.0] — 2026-10-21

### Changed
- parser(js): strip the type modifier from named exports in the regex fallback (#501 item 1) (#511)

## [0.78.0] — 2026-10-21

### Changed
- guard(go): block entries by depth and continuation, not per-shape regex (#506 item 1b) (#509)

## [0.77.0] — 2026-10-21

### Changed
- guard(go): a pointer's * must be glued to its type, not a product operand (#506 item 1) (#508)

## [0.76.0] — 2026-10-21

### Changed
- guard(go): bind receive-only channel params (#500 item 5) (#505)

## [0.75.0] — 2026-10-21

### Changed
- guard(go): step over type-parameter lists in func signatures (#500 item 4) (#504)

## [0.74.0] — 2026-10-21

### Changed
- guard: blank a carried block comment's closing */ (#500 item 3) (#503)

## [0.73.0] — 2026-10-21

### Changed
- guard(go): cut a trailing // comment once for every extractor (#500 items 1-2) (#502)

## [0.72.0] — 2026-10-21

### Changed
- guard(go): bind parameters of a signature wrapped across lines (#473) (#499)

## [0.71.0] — 2026-10-21

### Changed
- guard(ts): bind names after the inline and clause-level type modifier (#476) (#498)

## [0.70.3] — 2026-10-20

### Changed
- agent-eval: run the headless with/without arms in modelbench's sandbox (#497)

## [0.70.2] — 2026-10-14

### Changed
- guardstats: spike for same-session resolution of premature asks (#469)

## [0.70.1] — 2026-10-07

### Fixed
- fpreport: the symbol+window fallback no longer pairs an ask with an approved
  outcome whose edit fingerprint is known to differ. A denied ask could consume
  the outcome of the tweaked retry that followed it, so the denied ask was
  reported approved and the retry was not; in that case the approval count was
  right but latency and the per-version, per-reason and per-language buckets
  were credited to the wrong ask. An outcome that a guard older than #463
  window-joined to a differently-fingerprinted ask is no longer that ask's
  approval, and counts as unmatched unless another ask takes it. The
  duplicate-ask collapse now keys on the fingerprint as well, so two different
  edits logged in the same second stay two asks (#465).

## [0.70.0] — 2026-10-07

### Added
- guard: an `unjoined` record in `decisions.jsonl` (`mode: outcome`, `reason:
  fingerprint-mismatch`) when a PostToolUse outcome's edit fingerprint matches
  no ask and an in-window ask on the file was passed over only because its
  fingerprint differs. Since #461 that case wrote nothing, so a
  PreToolUse/PostToolUse fingerprint mismatch was indistinguishable from a
  denial. Written only when that ask is the last PreToolUse record on the file
  from the session, so a clean edit after a denied ask leaves none. The record
  names the ask in `ask_edit`, carries no symbols, trains nothing, and changes
  no join (#464).

## [0.69.0] — 2026-10-06

### Fixed
- guard: a PostToolUse outcome is no longer paired with an ask by the 5-minute
  window fallback when both carry an edit fingerprint and the fingerprints
  differ. A clean second edit to a file was recorded as the approval of a
  pending or denied ask on it, and the asked edit then approved the same ask
  again by fingerprint — two approvals from one ask, which is learned-allow's
  auto-allow threshold under `RUNECHO_GUARD_LEARN=1`. The window fallback
  remains for an ask or an outcome with no fingerprint (#461).

## [0.68.0] — 2026-10-06

### Fixed
- guard: the 5-minute window fallback that pairs a PostToolUse outcome with an
  ask now skips an ask known to be from a different session. A second
  session's unrelated edit to a file was recorded as the approval of the first
  session's ask on it — inflating `fpreport`'s approval rate and, with
  `RUNECHO_GUARD_LEARN=1`, training learned-allow on an approval nobody gave.
  An outcome with no `session` pairs exactly as before; an ask with no
  `session` is never skipped (#459).

## [0.67.0] — 2026-10-06

### Added
- guard: every record a hook process appends to `decisions.jsonl` (asks,
  defers, outcomes, `e6` refreshes) carries `session`, a 12-hex hash of the
  Claude Code session id, so edits can be grouped by session. The raw id is
  never logged. Absent on pre-commit records, on payloads with no
  `session_id`, on `parse-fail` records, and on a `timeout` or `panic` record
  written before the payload was decoded. Telemetry only: no decision or hook
  output changes.

### Fixed
- doctor: the hook-wiring check judges only the guard's own entries — the mode
  must appear as a whole flag, not as an assignment's value — so a user's
  unrelated hooks no longer read as a Fail, and output order is fixed. Store
  health classifies its integrity check like the store does (an I/O error is a
  Warn, not "restore a backup"), shows a recorded failure, and its remedies
  name `backups/history-backup.db` and `runecho-ir repo reindex --all` (which
  always re-checks) instead of `runecho-ir backup` (which refuses a corrupt
  store) (2026-10-03 audit).
- store: the integrity check reads every `quick_check` result row, not only
  the first, so an unreadable-page row can no longer hide real damage after
  it; SQLITE_CORRUPT raised while stepping (including on the first step)
  counts as damage, and damage rows read before another error still stand.

## [0.66.7] — 2026-10-03

### Changed
- diff: stop reporting internal symbols of a modified file as removed (filter once in computeDiff) (#454)

## [0.66.6] — 2026-10-03

### Fixed
- diff: a snapshot-vs-live diff no longer lists the unexported helpers and
  struct fields of a modified Go file as removed — only the live side dropped
  these internal kinds. They are now dropped once, in the diff engine, for
  both sides, so a diff between two stored snapshots (and `churn`) also stops
  reporting them, matching what `ir.InternalKinds` documents (CLI `diff`, MCP
  `diff`; 2026-10-03 audit).
- guardstats: the verdict audit runs git through `gitutil.Command`, gaining
  `core.fsmonitor=false` and `GIT_CONFIG_NOSYSTEM` in repos named by the
  decision log (2026-10-03 audit).

## [0.66.5] — 2026-10-03

### Changed
- store: the commit-time guard and runecho-ir's read and small-write commands
  (including the per-commit background `repo reindex`) open the store without
  the whole-file `PRAGMA quick_check` — ~3 s each on a ~0.9 GiB store, now
  ~0.1 s for `repo list`. The check always runs on backup, `repo prune`,
  `prune-missing`, `repo rm` and the hourly `reindex --all`, and on any other
  `runecho-ir` command once the last pass is over 24 h old, so every install
  gets periodic detection. A failed check is recorded in `history.db.corrupt`:
  the pre-commit guard and `runecho-mcp` warn, and the next `runecho-ir` command
  re-checks — failing until the store is repaired or restored, then clearing it
  (#441).

## [0.66.4] — 2026-10-03

### Fixed
- install: runecho now owns a marked `# >>> runecho >>>` block in each git hook
  instead of the whole file, so another tool's content in the same hook (e.g.
  kb-mcp's `kb-drift`) survives `runecho-ir install` / `repo add`. Legacy hooks
  migrate once, a `.runecho.bak` keeps the original, the guard no longer
  `exec`s and post-checkout no longer exits early. Malformed markers, symlinked
  hooks and non-shell hooks are refused without touching the file, with a
  warning when that leaves pre-commit without the guard. `--force` now only
  adds or migrates where runecho is already called outside its markers, and
  says so (#443).
- install.sh: `--hook` skips a pre-commit holding runecho's block, and
  otherwise overwrites an existing pre-commit only if it already matches
  exactly; anything else, including a guard-only hook pointing at an older
  binary path, is refused with a pointer to `runecho-ir install`, which
  migrates it in place (`--force` still overwrites) (#443).

## [0.66.3] — 2026-10-01

### Added
- mcp: tool annotations (`readOnlyHint`, `idempotentHint`, `openWorldHint`) on all
  six oracle tools, and `health` now lists enrolled repo names alongside the
  count (#429).

### Changed
- mcp: tightened `status`/`health`/`hash`/`diff` tool descriptions with explicit
  when-to-use guidance so agents pick the right tool without trial and error
  (#429).

## [0.66.2] — 2026-09-28

### Changed
- store: keep 12 reindex snapshots (was 30), churn window 10 (was 20); truncate and cap the WAL; Diff errors on a deleted snapshot (#441) (#444)

## [0.66.1] — 2026-09-27

### Changed
- runecho-mcp: open the store without the full-file quick_check (#438) (#442)

## [0.66.0] — 2026-09-27

### Changed
- guard: recognise JS regex literals in the literal stripper (#437) (#440)

## [0.65.0] — 2026-09-27

### Changed
- guard: a Go declaration inside a raw string no longer masks a real call (#436) (#439)

## [0.64.0] — 2026-09-27

### Changed
- guard: a JS declaration that is only template-literal text no longer masks a real call (#430) (#435)

## [0.63.0] — 2026-09-26

### Changed
- guard: don't read JS/TS class and object-literal method definitions as calls (#431) (#434)

## [0.62.0] — 2026-09-26

### Changed
- guard: resolve brace-constrained generic function defs and TS lib types (#419) (#433)

## [0.61.0] — 2026-09-26

### Changed
- guard: contract check lists both sides of a rename and quotes hostile paths on stderr (#427) (#428)

## [0.60.0] — 2026-09-26

### Changed
- guard: list contract changed files with -z so non-ASCII names match (#422) (#426)

## [0.59.0] — 2026-09-26

### Removed
- guard (#414): the E5 `duplicate-symbol` check. It produced 0 true positives in
  139 asks, and after #181 it could only act on Go, where the compiler already
  rejects a redeclaration. `RUNECHO_GUARD_DUPLICATE` is now inert, and hook
  records no longer carry a `duplicate-symbol` key. The `--protocol` output
  keeps the name, always `skipped` with reason `retired`, because removing a
  check forces protocol 2.

## [0.58.0] — 2026-09-26

### Changed
- guard: check staged files whose path contains a space (#417) (#424)

## [0.57.0] — 2026-09-25

### Changed
- guard: cut var-type and dropped-import hook cost below the #415 latency gate (#420)

## [0.56.0] — 2026-09-24

### Changed
- guard (#335, #295): the five pre-hunk seeds (open-string state, and for Python
  the dict, bracket and two def-signature depths) now share one per-line rule
  (`advanceSeed`) instead of ten hand-kept copies. Each file is walked once:
  - Pre-commit reads each staged file once for seeding, instead of up to nine
    times.
  - The hook computes every block's seed in a single walk: 56–71% faster (a late
    Edit on a 3,000-line file dropped from 4.0 ms to 1.7 ms).
  - Verdicts are unchanged; a golden captured from the old code pins all five
    seeds from both paths.

### Fixed
- guard: on an unenrolled tree, call-shape now receives the same five seeds as
  on an enrolled one. With only the open-string seed, a kwarg line inside a call
  opened above the edit read as a rebinding and hid a misspelled keyword.

## [0.55.0] — 2026-09-24

### Fixed
- guard (#413): the pre-commit staged diff is now plumbing `git diff-index
  --cached -p -M` instead of porcelain `git diff --cached`. With
  `diff.noprefix`, `diff.mnemonicPrefix` or `color.ui=always` set, in user or
  repo config, no file header parsed, so every pre-commit check silently passed
  on nothing. The switch also means a repo-local `diff.external` or
  `diff.<driver>.textconv`/`.command` can no longer run a program on the
  commit path.
- `.gitignore` now covers `go build .` output inside `cmd/<name>/`.

### Documentation
- `gitutil.Command` and SECURITY.md now say precisely which config-defined
  programs git can still run (filter drivers under `archive` and working-tree
  `diff --name-only`, network config under the self-update fetch), and
  SECURITY.md no longer claims RunEcho makes no network calls (#375).

## [0.54.2] — 2026-09-23

### Changed
- freshness (#375): the installed binaries are now kept at the newest release by
  the hourly periodic job instead of by the git hooks. `runecho-ir install
  --periodic`, run from inside the runecho checkout (or with
  `--source=<checkout>`), adds a second hourly entry, `runecho-ir freshen
  <git-common-dir>` (a `:30` crontab line, or the `com.runecho.freshen`
  LaunchAgent). It is separate from the reindex entry, so a binary that
  predates it can only fail its own line, never the reindex. Each tick lists
  origin's release tags
  (`ls-remote`). When the installed binary is behind, it fetches, checks that
  the tag's commit is on origin's default branch, and runs `install.sh` from a
  `git archive` export of that commit with `RUNECHO_VERSION=<tag>`. The
  checked-out tree is never executed. Each tick logs one `freshen:` line.
- The post-merge/post-checkout hooks now only warn (`version-check --quiet`,
  offline). They no longer rebuild.
- `runecho-ir version-check --reinstall` now installs origin's newest release
  through the same path. It no longer builds the checked-out tree.
  `--reinstall --quiet`, the body of hooks installed before this change, stays
  the offline advisory. An old hook therefore never fetches or builds, even
  before `runecho-ir install` rewrites it.
- Re-running `install --periodic` outside the checkout keeps an existing
  freshen entry.
- A run that finds `$RUNECHO_HOME/freshen.lock` held skips instead of
  queueing.
- The install timeout is a hard limit: it kills install.sh's whole process
  group.
- `$RUNECHO_HOME/no-auto-install` is an opt-out that cron and launchd can see
  (they don't read `RUNECHO_NO_AUTO_INSTALL` from a shell profile).

### Removed
- The #373 HEAD-containment gate. It guarded against running the checked-out
  tree, which nothing does anymore, and it had left auto-refresh inert on
  nearly every branch.

## [0.54.1] — 2026-09-23

### Changed
- types: close the boundary-typing gaps from #365 in idiomatic Go, with no
  change to the wire format. The MCP `structure` schema's `detail` enum and
  `ParseDetail` now share one list; `tools/call` results are a typed
  `ToolResult`; `FileDiff.Status` is a `snapshot.FileStatus` with constants; and
  `ir.SymbolKinds` names all eight symbol kinds, pinned by a test against what
  the IR generator actually emits. The `SymbolDelta` comment had listed four.

## [0.54.0] — 2026-09-23

### Added
- guard: a repeat out-of-scope contract ask is asked once per file, not once per
  edit (#209). Once this session has **approved** an edit to a file under the
  active contract, further edits to that file stop asking — keyed on (session,
  activation hash, file), recorded only from an observed PostToolUse approval
  joined by edit fingerprint, never from the ask. The scope itself does not
  change: other out-of-scope files still ask, other sessions still ask, and
  re-activating edited contract text starts clean. Approvals under
  `bypassPermissions`/`dontAsk` are not remembered. `RUNECHO_GUARD_CONTRACT_ONCE=0`
  turns it off. Store: `$RUNECHO_HOME/contract-approvals.json` (1024 entries,
  7-day TTL).
- guard: decision records carry `suppressed` (e.g. `["contract"]`) when a check
  fired and was silenced before rendering, and `fpreport` shows it per check as
  `+N suppressed` (JSON `suppressed`), deduped against hook re-invocation. It is
  not an ask: the would-have-asked volume is `total + suppressed`.

## [0.53.1] — 2026-09-13

### Changed
- build: raise the Go floor to 1.26 (#407) (#409)

## [0.53.0] — 2026-09-12

### Changed
- guard: name only the remedies that can actually silence what fired (#267) (#408)

## [0.52.0] — 2026-09-12

### Changed
- guard: reach the user with no store at all with the enrollment notice (#402) (#405)

## [0.51.0] — 2026-09-12

### Added
- guard: `--protocol`, a versioned stdin/stdout verification protocol (#394).
  An edit in, a `protocol: 1` verdict document out — every check reported exactly
  once, `unknown` never collapsed into `ok`, and per-check evidence. Anything that
  can write JSON to a pipe now gets the same verdicts the Claude Code hook gets,
  without impersonating a hook payload.

### Changed
- guard: `runHookMode` split into a verification core (`verifyEdit`) and a hook
  renderer, so the Claude Code hook is one renderer over the core rather than the
  architecture itself (#394). No change to what the hook says or logs — pinned by
  a byte-level characterisation golden.

## [0.50.0] — 2026-09-11

### Changed
- guard: say once when an edit lands in an unenrolled git repo (#392) (#403)

## [0.49.1] — 2026-09-10

### Changed
- guard/ir: record what each check CLAIMED, so fpaudit can rate more than one of them (#393) (#401)

## [0.49.0] — 2026-09-10

### Changed
- guard: say so when an edit-scope contract is filed under a sibling worktree (#385) (#400)

## [0.48.0] — 2026-09-10

### Changed
- guard: generate pyBuiltins from the interpreter instead of curating it (#387) (#395)

## [0.47.3] — 2026-09-09

### Changed
- test(guard): ruff-adjudicated Python resolve differential (#313) (#391)

## [0.47.2] — 2026-09-01

### Changed
- guardstats: fpaudit stops scoring reserved words/masking-gap leaks as correct catches (#360) (#383)

## [0.47.1] — 2026-09-01

### Changed
- guard,ir: fix enrollment lifecycle — unpurgeable rows and dead-root resolution (#370)

## [0.47.0] — 2026-09-01

### Changed
- guard: read the staged diff from the worktree being committed (#369)

## [0.46.4] — 2026-08-29

### Changed
- security: require the checked-out revision to be trusted before auto-reinstall (#373)

## [0.46.3] — 2026-08-28

### Changed
- guard,ir: give pre-commit a panic barrier, and stop installCron destroying a crontab

## [0.46.2] — 2026-08-28

### Changed
- bench(hookmutate): sandbox the run and prove the tests reach the mutated tree (#367)

## [0.46.1] — 2026-08-26

### Added
- `diff --since` and `verify` now report which paths the indexer declined and
  why. `--json` carries two arrays — `skipped` (files it could not read; match
  exactly, fail closed) and `ignored_paths` (directories it did not enter; match
  by prefix, informational) — plus `skipped_truncated`. The text output gains a
  `NOT EXAMINED` block. Closes the fail-open where a symbol deleted from an
  unindexed language (`.java`, `.c`, `.php`, …) produced a clean diff at exit 0
  with empty stderr. Non-code files are never in `skipped`, so a consumer can
  fail closed on it without blocking documentation changes. The two-snapshot form
  (`diff <id-a> <id-b>`) omits both keys — it never walks the filesystem, so it
  cannot answer the question. The MCP `diff` tool clips its list harder, being a
  context-economy surface.
  ([harness#21](https://github.com/inth3shadows/harness/issues/21))
  The skip list is bounded per class rather than by one shared ceiling, so
  truncation always drops the compressible kind: `unsupported_language` and
  `cap_reached` (re-derivable from the path) share one budget, permission errors
  and unfollowable links share another and are never displaced, and the
  informational `ignored_paths` array spends neither. Measured on a 1200-file
  Java repo containing one unreadable subtree, the shared budget discarded the
  permission error in favour of 999 rows the consumer could have derived from a
  file extension, and reported `root_unreadable: false` at exit 0. An abridged
  `ignored_paths` no longer raises `skipped_truncated`.

### Changed
- The walk's decision about each entry is now a pure decision table
  (`internal/ir/walkdecision.go`) that the walk callback reads, instead of a
  nest of branches that decided as it went. Five review rounds on the branch
  nest produced 12/18/11/11/10 findings, a flat rate where every round's fixes
  caused the next round's regression, and every one had the same shape: one
  branch decided an axis differently from another branch facing the same state.
  A generated cross-product over all 1152 states proves no state falls through
  the table and no branch returns a decision the table does not name.
- An unresolvable symlink is dropped from `skipped` only on POSITIVE evidence
  that its target is a file: a curated `documentExtensions` table (docs, config,
  images, fonts, media, archives). "Has an extension and is not source" is not
  that evidence — `deps -> <unreadable>/deps.v2` was read as a file we do not
  care about and silently dropped, discarding an entire unexamined Go subtree
  with `skipped: []`, `root_unreadable: false` and exit 0. Dotted directory
  names (`deps.v2`, `python3.11`, `node-18.20.4`, `src.bak`, `pkg.d`) are
  ordinary. Anything the table does not vouch for now fails closed.
- An unresolvable symlink is classified by its TARGET's base name (`os.Readlink`,
  which does not follow, so it answers even when the target is unreadable), not
  by the link's own. `README -> <unreadable>/README.md` and
  `LICENSE -> <unreadable>/LICENSE` were indistinguishable by the link name, so
  both were recorded as `unreadable_dir` and both blocked every documentation
  change; the first now correctly drops out and the second stays honestly
  ambiguous, where failing closed is right. The path reported is still the
  link's own.
- An unresolvable symlink to source records `unreadable_file`, not
  `unreadable_dir`. Reason strings are read by humans and calling a file a
  directory is false; behaviour under the prefix rule is unchanged.
- An unresolvable symlinked ROOT sets `root_unreadable`. The root is resolved
  before the walk, so it only arrives as a link when resolution failed — and
  that walked one entry, indexed zero files, recorded nothing, and reported a
  vacuous 100% coverage.
- A dot-name that is always a FILE — `.gitignore`, `.npmrc`, `.env`,
  `.editorconfig`, `.dockerignore` and the rest of a curated `documentDotNames`
  table — classifies as a document rather than as "no extension, so it may be a
  directory". Left as the latter it started failing CLOSED: a commit touching
  `.npmrc` was blocked by an entry reading `unreadable_dir`, on a file.
  Directory dot-names (`.github`, `.venv`, `.vscode`, `.tox`) are deliberately
  absent and still fail closed.
- A file whose name is entirely a leading dot is classified as a dotfile only
  when the dot-name is not itself a known language: `.github` has no extension,
  `.go` is Go source. `filepath.Ext(".github")` returns `".github"`, which had
  classified every dot-named directory as a file with an unknown non-code
  extension.

### Fixed
- The ignore list is no longer applied to the walk root itself. A repo whose
  directory is named `testdata`, `vendor`, `dist`, `venv`, or `node_modules` had
  its entire walk pruned: zero files indexed, and a vacuous 100% coverage,
  because `SupportedSeen` was also 0.
- File extensions are matched case-insensitively when selecting a parser.
  `A.GO` and `B.PY` were previously neither indexed (parsers match exactly) nor
  reported (the source-extension table deliberately omits languages we parse).
- `.mts`, `.cts`, `.pyi`, `.pyx`, `.pxd`, `.rake`, `.gemspec`, `.zsh`,
  `.fish` and `.ksh` are now recognised as source. Several belong to
  language families RunEcho advertises support for, where a silent hole is least
  expected; a new test requires every advertised family to be either parsed or
  named.

## [0.46.0] — 2026-08-20

### Changed
- guard: tokenise deps-go abstain reasons and close the round-two review gaps (#364)

## [0.45.0] — 2026-08-20

### Changed
- guard: record why a check abstained, not just that it found nothing (#359) (#363)

## [0.44.1] — 2026-08-20

### Changed
- fix(guard): bind JS/TS function parameters (#302) (#361)

## [0.44.0] — 2026-08-19

### Changed
- guard: persist per-check verdicts to decisions.jsonl (#333) (#358)

## [0.43.1] — 2026-08-15

### Changed
- fix(store): bound history.db growth; mcp flag handling; #333/#202 closeouts (#357)

## [0.43.0] — 2026-08-12

### Changed
- guard: runecho-ir doctor — is this install actually wired? (#331) (#350)

## [0.42.5] — 2026-08-12

### Changed
- ci: gate autorelease on CI success, not just a push to master (#347) (#349)

## [0.42.4] — 2026-08-12

### Changed
- ci: commit and wire the skip-gate self-test (#348)

## [0.42.3] — 2026-08-12

### Changed
- ci: write the skip-gate report to the job log, not just the summary (#345)

## [0.42.2] — 2026-08-12

### Changed
- ci: fail the build on an unexpected skipped test (#343)

## [0.42.1] — 2026-08-12

### Changed
- ci: make skipped tests visible in the run summary (#342)

## [0.42.0] — 2026-08-12

### Changed
- guard: pin findings 5-7 of the lint differential by mutation (#333) (#341)

## [0.41.0] — 2026-08-12

### Changed
- guard: oracle-differential harness for the lint substrate (#333 P2-2) (#340)

## [0.40.0] — 2026-08-11

### Changed
- guard: fix six lint-substrate defects found in post-merge review (#333) (#339)

## [0.39.0] — 2026-08-11

### Changed
- guard: gated pre-write lint substrate (#333) (#338)

## [0.38.0] — 2026-08-11

### Changed
- guard: typed per-check result — Verdict/CheckResult (#330) (#337)

## [0.37.0] — 2026-08-11

### Changed
- guard: hook timeout / hang fail-open (#332) (#336)

## [0.36.0] — 2026-08-11

### Changed
- guard: RUNECHO_HOME hook-install warning (#301) + converge Python bracket trackers (#294) (#334)

## [0.35.2] — 2026-08-07

### Changed
- spike(#323): measure gopls oracle fallback for GoVarType v.Method() misses (#327)

## [0.35.1] — 2026-08-07

### Changed
- spike: measure elapsed time from ask to definition for premature findings (#328)

## [0.35.0] — 2026-08-07

### Changed
- guard: give file-scope/qualified/deps-go their own ask text (#269) (#325)

## [0.34.0] — 2026-08-07

### Changed
- guard: local-variable-type method check for v.Method() (#312 slice 1) (#321)

## [0.33.0] — 2026-08-07

### Fixed
- guard: record approvals that take longer than five minutes to arrive, instead of silently dropping the outcome. The PostToolUse recorder and `fpreport` now join an ask to its outcome by an edit-content fingerprint (falling back to the original file+time-window match for records from older guards), instead of requiring the approval to land within a fixed 5-minute window of the ask (#300)

### Changed
- guard: `RUNECHO_GUARD_QUALIFIED` (Go same-repo qualified-call check) is now **default ON** — `RUNECHO_GUARD_QUALIFIED=0` to disable. The compiler-oracle differential now measures the check for false positives (it previously measured only reach): 0 proven false positives over this repo and 472,938 lines of `golang.org/x/text`. `RUNECHO_GUARD_DEPS_GO` stays default off pending a real dogfood window — see TECHNICAL.md's posture note (#314)

## [0.32.0] — 2026-08-06

### Changed
- guard: extract multi-line JS/TS named imports (#304) (#319)

## [0.31.0] — 2026-08-06

### Changed
- guard: index unexported Go symbols and check bare unexported calls (#310)

## [0.30.0] — 2026-08-06

### Changed
- guard: adjudicate resolution verdicts with the Go compiler (#308)

## [0.29.3] — 2026-08-06

### Changed
- Audit fixes: contract CLI tests, runHookMode decomposition, MCP smoke test (#305)

## [0.29.2] — 2026-08-06

### Changed
- feat(guardstats): fpaudit — replace approval telemetry with a git-history verdict (#303)

## [0.29.1] — 2026-08-05

### Changed
- fix: wire the PostToolUse outcome recorder into every shipped config (#299)

## [0.29.0] — 2026-08-05

### Changed
- guard: make ExtractDefs' Python order deterministic (#298)

## [0.28.0] — 2026-08-05

### Changed
- guard: resolve Python brace state per position, not per line (#297)

## [0.27.0] — 2026-08-05

### Changed
- guard: fix multi-line dict-key false negative in appendConstRefs/defNames (#290)

## [0.26.0] — 2026-08-04

### Changed
- guard: fix 7 extract.go false positives/negatives (#274-#280) (#288)

## [0.25.0] — 2026-08-04

### Changed
- parser(shell): replace maskShell with tree-sitter-bash (#281, #282) (#287)

## [0.24.0] — 2026-08-04

### Changed
- guard: gate the clean path on the findings, and pin the two unpinned buckets (#268 follow-up) (#283)

## [0.23.0] — 2026-07-31

### Changed
- guard: give file-scope, qualified and deps-go their own decision-log buckets (#268) (#270)

## [0.22.0] — 2026-07-31

### Changed
- guard: answer call-shape on trees the store cannot resolve (#261) (#266)

## [0.21.3] — 2026-07-31

### Changed
- ci: build the Docker image and smoke-test the MCP server over stdio (#265)

## [0.21.2] — 2026-07-31

### Changed
- build: add a Dockerfile and glama.json for the Glama MCP directory (#264)

## [0.21.1] — 2026-07-31

### Changed
- test: isolate the RUNECHO_GUARD_* family from the test process (#262)

## [0.21.0] — 2026-07-30

### Changed
- parser: an f-string or bytes literal is not a Python docstring (#244 follow-up)

## [0.20.0] — 2026-07-30

### Changed
- guard: report keyword arguments a declaration does not accept (#243 slice 1) (#260)

## [0.19.0] — 2026-07-29

### Changed
- guard: extract Python call shape from a diff (#243 step 1) (#259)

## [0.18.0] — 2026-07-29

### Changed
- guard: stop reading a string literal nested in an f-string interpolation as code (#256) (#257)

## [0.17.19] — 2026-07-29

### Changed
- fix(fpreport): count symbol-less asks instead of dropping them (#254) (#255)

## [0.17.18] — 2026-07-29

### Fixed

- `fpreport` counted one tool call several times when the agent harness re-ran the
  PreToolUse hook for it ([#252](https://github.com/inth3shadows/runecho/issues/252)).
  Repeated ask records now collapse to one event at read time. Both sides of the
  rate move: duplicates enlarged the denominator, and because `consumed` is keyed
  per outcome rather than per ask, duplicate asks could also each claim a
  different approval. The denominator falls faster, so duplication **deflated**
  the reported rate and flattered the guard — and `--max-rate` inherited that as a
  bias toward passing. On a 20,799-record log: 632 asks / 457 approved = 72.3%
  before, 552 / 436 = 79.0% after.

  Two second-order effects worth knowing:
  - A smaller ask count shrinks `--max-rate` gate **eligibility**. A window near
    the 20-ask floor can drop below it and skip the gate (announced on stderr, not
    silently) — on that log `--days=3` goes 33 asks to 20.
  - `UnmatchedOutcomes` rises, because collapsed asks release the outcomes their
    duplicates had claimed. Its note no longer reads that as a missing or rotated
    log; outcomes are recorded per file, so repeat edits re-emit them routinely.

  `decisions.jsonl` is unchanged; it stays a faithful record of what the hook was
  asked. Only the reader changed.

## [0.17.17] — 2026-07-29

### Changed

- `runecho-ir contract activate|deactivate` now default `--session` to
  `$CLAUDE_CODE_SESSION_ID` when the flag is omitted, so binding a contract at
  task start no longer requires pasting a UUID ([#12](https://github.com/inth3shadows/runecho/issues/12), D3a).
  An explicit `--session` still wins. With neither available the commands refuse
  with a usage error rather than binding to an empty session — the guard abstains
  on an empty session id, so a silent bind would report success and then never
  speak again.

## [0.17.16] — 2026-07-29

### Changed
- ci: gate pull requests on the hook-fixture mutation sweep (#250)

## [0.17.15] — 2026-07-28

### Changed
- bench: commit the hook-fixture mutation sweep, plus the two gaps it exposed (#249)

## [0.17.14] — 2026-07-28

### Changed
- test: score the phases 1-3 hook fixtures, replace the four that caught nothing (#248)

## [0.17.13] — 2026-07-28

### Changed
- test: replayable hook fixtures for the contract check (#227, phase 5) (#247)

## [0.17.12] — 2026-07-28

### Changed
- test: replayable hook fixtures for the file-scope check (#227, phase 4) (#246)

## [0.17.11] — 2026-07-28

### Changed
- test: replayable hook fixtures for the dropped-import check (#227, phase 3) (#245)

## [0.17.10] — 2026-07-24

### Changed
- test: replayable hook fixtures for the dangling-refs check (#227, phase 2) (#242)

## [0.17.9] — 2026-07-24

### Changed
- triage-check: reject an out-of-range --genuine instead of printing a negative FP rate (#236) (#241)

## [0.17.8] — 2026-07-24

### Changed
- contract: abstain on a negation-only contract instead of asking on every edit (#234) (#239)

## [0.17.7] — 2026-07-24

### Changed
- test: replayable hook-fixture harness + duplicate-symbol cases (#227, phase 1) (#238)

## [0.17.6] — 2026-07-24

### Changed
- fix: canonicalize guard version stamp so one release is one bucket (#233) (#237)

## [0.17.5] — 2026-07-24

### Changed
- fix: fold guard-freshness auto-reinstall into installHooks (#228) (#232)

## [0.17.4] — 2026-07-24

### Changed
- deps: gotreesitter 0.20.2 → 0.47.0, verified by parsing all six languages (supersedes #213) (#231)

## [0.17.3] — 2026-07-24

### Changed
- review fix: a third copy of the grammar tag list, in the eval harness (#230)

## [0.17.2] — 2026-07-24

### Changed
- fix: release binaries shipped without the Rust and Ruby grammars (#229)

## [0.17.1] — 2026-07-24

### Changed
- **`structure`'s default response no longer carries per-symbol content hashes.**
  `detail=symbols` (the default) returns each symbol's `name`/`kind`/`line` and
  the per-file `hash` and `refs` as before, but omits `symbols[].hash`. On this
  repo that is 76,278 → 36,724 tokens, a 52% cut; ~60% of the old payload was
  1,864 unique SHA-256 strings. **A client reading `symbols[i].hash` from a
  default call must now pass `detail=hashes`**, a new tier returning the previous
  shape exactly. No files, symbols, kinds, lines or refs changed (#224).

## [0.17.0] — 2026-07-24

### Changed
- guard: complementary build constraints are not a duplicate (#225)

## [0.16.1] — 2026-07-23

### Changed
- bench: measure context-token cost of every surface, and correct the README (#201) (#223)

## [0.16.0] — 2026-07-23

### Changed
- guard: multi-candidate did-you-mean, and the allocation bug behind it (#200) (#222)

## [0.15.2] — 2026-07-23

### Changed
- triage-check: real i18n Gate-4 run (DECLINE) + the detector fixes it forced (#221)

## [0.15.1] — 2026-07-23

### Changed
- triage-check: i18n-keys detector — the plugin contract holds (#220)

## [0.15.0] — 2026-07-23

### Changed
- guard: cap the contract read, and make per-check FP rates derivable (#218)

## [0.14.0] — 2026-07-23

### Changed
- guard: close a reachable DoS, a fail-closed panic path, and a prompt-injection surface (#212)

## [0.13.0] — 2026-07-23

### Added
- guard: every `decisions.jsonl` record now carries `gv`, the guard binary version
  that wrote it. `fpreport` groups by it, warns loudly when a window spans more
  than one build, and takes `--gv <version>` to scope a report to a single one
  (#207).

### Security

- **Reachable DoS in `golang.org/x/text` (GO-2026-5970).** `ir.normalizePath`
  NFC-normalizes the relative path of every indexed file, so a crafted file
  name could spin forever inside `x/text`. The walk only checks for
  cancellation *between* files, so the hang bypassed `DefaultGenerateTimeout`
  entirely — and the same function is on the auto-refresh path the PreToolUse
  guard uses. Bumped `x/text` to v0.39.0 and `x/sys` to v0.44.0
  (GO-2026-5024, Windows, unreachable). `govulncheck ./...` is now clean.
- **A panic in `runecho-guard --hook-mode` blocked the edit instead of
  deferring it.** A Go panic exits status 2, which Claude Code reads as "block
  this tool call" — the inverse of the guard's fail-open contract. Hook modes
  now run under `deferOnPanic`, which buffers the response, discards it on
  panic, warns on stderr, and exits 0.
- **Repo-controlled file paths reached the agent unsanitized.** The
  dangling-refs and duplicate-symbol warnings joined repo-relative paths into
  `permissionDecisionReason`. Symbol names are identifier-constrained; POSIX
  file names are not, so a file named with embedded newlines and prose could
  plant text in the string the agent reads at a permission decision point. All
  repo-derived paths now pass through `sanitizeReasonPath`.
- **Periodic reindex log moved out of `/tmp`.** `--periodic` wrote to the
  fixed path `/tmp/runecho-reindex.log`, a symlink target on a shared host.
  It now writes to `$RUNECHO_HOME/logs/reindex.log` (0700). The dependency
  export cache is likewise 0700/0600 rather than 0755/0644.
- **Supply chain.** All GitHub Actions pinned to commit SHAs (the release jobs
  hold `contents: write`), Dependabot added for `github-actions` and `gomod`,
  and release archives now carry Sigstore build provenance — verify with
  `gh attestation verify <archive> -R inth3shadows/runecho`.

### Changed

- `fpreport --max-rate` no longer evaluates a mixed-version window. It skips with
  a stderr note naming `--gv`, the same way it already skips below the minimum ask
  count — gating on an average across two different programs is worse than not
  gating. Measured motivation: the same log reported a 70% approval rate over 30
  days and 19% over the trailing 2, because the installed binary had been six
  releases stale.
- **Minimum Go for source builds is now 1.25** (was 1.24). Forced, not chosen:
  both `x/text@v0.39.0` and `x/sys@v0.44.0` declare `go 1.25.0`, and no lower
  `x/text` carries the GO-2026-5970 fix.
- `SECURITY.md` documented store permissions as `0755`/`0644`; the code has
  used `0700`/`0600` for some time. Corrected, and the guard's panic posture
  and path-sanitization are now documented there.
- `install.sh` rejects a `RUNECHO_BIN_DIR` containing shell metacharacters,
  matching the quoting rule `cmd/runecho-ir/install.go` already applied.

## [0.12.3] — 2026-07-23

### Changed
- contract: the edit-scope guard dimension (#12 D2) (#206)

## [0.12.2] — 2026-07-23

### Changed
- install: ship the Rust and Ruby grammars (they were inert in the real binary) (#199)

## [0.12.1] — 2026-07-23

### Changed
- contract: edit-scope contracts — format, V9 storage, CLI (#12 D1)

## [0.12.0] — 2026-07-23

### Changed
- parser: fix two logic bugs in the Rust and Ruby parsers, add fuzz + invariants (#197)

## [0.11.1] — 2026-07-23

### Changed
- snapshot: single deletion path + orphan invariants (#196)

## [0.11.0] — 2026-07-23

### Changed
- parser: add Ruby (.rb) support (#195)

## [0.10.0] — 2026-07-23

### Changed
- parser: add Rust (.rs) support (#194)

## [0.9.3] — 2026-07-22

### Changed
- bench: let the captured corpus measure the qualified-call checks (#171 Part A) (#186)

## [0.9.2] — 2026-07-21

### Fixed
- Three guard false negatives found by a retroactive adversarial review of the
  v0.7.1–v0.9.0 releases, each a missed hallucination and each now regression-tested:
  - **Lambda default-value arguments leaked into the known set** (v0.9.0). A lambda
    whose default is a multi-argument call (`lambda cfg=build(a, b): …`) bound the
    call's arguments (`b`) as if they were parameters, so a later hallucinated
    `b()` was masked. `pyLambdaParams` now splits the parameter list with the same
    bracket-aware splitter the `def` path uses.
  - **A non-unique `old_string` could seed the wrong string state** (v0.7.1). Under
    a `replace_all` edit (which the hook does not parse) a duplicated full-line
    block straddling a docstring boundary could seed "open string" state and mask
    a hallucinated call in the replacement. `blockStartLine` now returns no match
    when the block appears in more than one place — fail-open toward flagging.
  Also fixed a related false positive:
  - **The duplicate-symbol check reported cross-language collisions** (v0.8.0).
    Editing a Go file that adds `main` warned about a sibling Python `def main` in
    the same directory, contradicting the check's own premise that Go and Python
    are separate namespaces. Candidate definitions are now filtered to the same
    language, not just the same directory.

## [0.9.1] — 2026-07-21

### Added
- `runecho-ir fpreport` — the guard's observed false-positive rate, read from
  `decisions.jsonl`. It joins each ask to its outcome symbol-exactly (not by the
  loose file-and-time-window guess) and reports the fraction the agent approved
  anyway, broken down by check and language, plus the most-approved symbols and
  loudest repos. `--json` for machines, `--max-rate F` for CI/cron gating (exit 2 = tripped
  or bad flag, 1 = no log/skip, 0 = pass; gated to ≥20 asks, and the gate result
  is also in the JSON `gate` object). The approval rate is an upper
  bound on the true FP rate — some approvals are genuine fixes, not dismissals —
  and is meaningful only while the guard actually prompts (a hook that discards
  the guard's output makes every "approval" an artifact). Complements
  `guard-stats`, which reports ask volume rather than correctness.

## [0.9.0] — 2026-07-21

### Fixed
- The guard no longer false-positives on a Python parameter used as a callable.
  A `Callable`-typed parameter (`def pump(transform: Callable[[str], Any]): out =
  transform(line)`) or a lambda argument (`lambda name, fetch: fetch()`) is bound
  by its signature, so calling it is not a hallucination — but neither the
  definition extractor (which sees only `def`/`class`) nor the assignment-target
  fold recognized it. `PyParamNames` now folds parameter names from every `def`,
  `async def`, and `lambda` signature (multi-line signatures included) into the
  known set. It binds the parameter NAME only, never its type annotation, so a
  genuine hallucinated call to a type (`def f(cb: Handler): Handler()` where
  `Handler` is undefined) is still caught. This was the last surviving Python
  false-positive class in six weeks of live decision logs; replaying that corpus,
  the reproducible violation false positives drop from 18 to 0, with the synthetic
  benchmark's 100%% recall / 0%% false-positive rate unchanged.

### Changed
- Positioning aligned across every surface, and scoped honestly. The README lede,
  `docs/runecho-vs-field.html`, and the GitHub description had drifted into three
  different pitches — "code-truth oracle", "prevention, not detection", and a
  claim to stop agents writing bad symbols outright. All three now lead with the
  same thing: RunEcho is one cheap layer, not the whole answer, and it catches
  **4 of 9** real hallucinations in its own N=15 corpus, with the 5 qualified-position
  misses named rather than buried. A guard that overclaims is a guard people turn
  off, and a guard that is off protects nothing — so the scope is stated in the
  lede instead of the appendix.

## [0.8.0] — 2026-07-21

### Fixed
- The duplicate-symbol guard (E5) no longer fires on Python or JS/TS. Its
  same-directory rule encodes Go's package==directory model, where two files in
  one directory sharing a top-level name genuinely collide. Python and JS/TS
  files are independent module namespaces, so `scripts/a.py` and `scripts/b.py`
  can both define `main()` with nothing shared between them — which is how a
  directory of independent entry-point scripts is supposed to look. Every
  Python and JS duplicate ask in six weeks of live decision logs was this false
  positive: `main` most of all (20 of 35), plus per-script helpers (`pad`,
  `parseArgs`, `escapeHtml`) and re-declared TS types. Go is unchanged and still
  warns. The cost is no longer flagging a genuine Python/JS reimplementation —
  a style concern with no compile or runtime consequence, in a guard whose job
  is catching hallucinated symbols.

## [0.7.1] — 2026-07-21

### Added
- RunEcho ships as a **Claude Code plugin**. `/plugin marketplace add
  inth3shadows/runecho` then `/plugin install runecho-guard@runecho` wires the
  `PreToolUse` guard with no hand-merged JSON, and uninstalls cleanly — the
  supported alternative to pasting `install.sh --print-hook-config` output into
  `~/.claude/settings.json`. The repo serves as its own marketplace. The plugin
  carries wiring only, never the binary: `hooks/guard.sh` resolves
  `runecho-guard` from `PATH`, `$RUNECHO_BIN_DIR`, then `~/.local/bin`, and
  defers silently when none match, so enabling the plugin without installing the
  binary costs nothing instead of erroring on every edit. `--print-hook-config`
  remains as the fallback where plugins are unavailable.
- **Releases are cut automatically on merge to `master`.** A merged fix no longer
  waits for someone to remember to tag it. The bump level comes from the commit
  subject's prefix — `guard:`/`parser:` bump minor, `docs:`/`chore:` cut no
  release at all, anything else bumps patch — after which `CHANGELOG.md`'s
  `[Unreleased]` section is renamed to the new version, committed, tagged, and
  published by goreleaser in one atomic push. The decision logic lives in
  `scripts/next-release.py` with its own test suite (`scripts/next-release-test.py`,
  run by the release workflow) rather than inline in YAML, because a workflow that
  pushes tags is the wrong place to find out a regex was wrong. The tradeoff is
  deliberate: `guard:` covers both a false-positive fix and a new check, so the
  resulting semver is mechanically consistent rather than semantically precise.

### Fixed
- The edit-time guard no longer scans docstring prose or SQL string contents as
  code. A Claude Code hook edit whose new text began inside a pre-existing
  docstring was validated without the string-masking state that sits in the
  untouched lines above it, so prose words followed by a parenthetical
  (`candidates (#47)`) and SQL keywords (`VALUES (`) read as calls to undefined
  symbols. Replaying six weeks of live decisions, this was the single largest
  false-positive class — 37 of 40 reproducible cases, ~92%. (Shipped in the
  v0.7.1 binary; this note was added retroactively.)
- Guard no longer false-positives on bare calls to locally-bound callables. It
  now folds local binding targets into the additive known set — JS/TS
  destructures and `useState` setters (#156), and Python assignment targets
  (`handler = HANDLERS[key]; handler(payload)`). Extraction is deliberately
  precise (assignment/declarator targets only, never a parameter's type
  annotation or a keyword argument) so a genuine hallucination of the same name
  is still caught. Promotes the two tracked corpus false positives
  (`js-fp-dynamic-callable`, `py-fp-local-callable`) to true negatives.

## [0.7.0] — 2026-07-12

44 commits since 0.6.0: parser fidelity, guard hardening, and CLI/IR features.

### Added
- `runecho-ir guard-stats` subcommand for guard decision-log summaries (#100).
- `runecho-ir churn --json` output, matching the existing `diff --json` shape (#95).
- Glob-pattern support in `.runechoguardignore` (e.g. `track*`) (#94).
- Offset-based pagination for the MCP `locate` tool on large repos (#97).
- JS/TS parser: AST-based import/export extraction replacing the regex pass, plus
  a regex fallback when the grammar gives up (#98, #109).
- Generic-instantiated call detection for the guard: `Foo<T>(x)` in TS/JS and
  `Foo[int](x)` in Go (#124, #126).
- `codegraph_render.py` + `make graph` — scoped call-graph SVG rendering tool (#78).

### Changed
- `repo reindex` is now incremental — unchanged files are skipped instead of
  re-parsed on every run (#99).
- Struct/class bodies are now hashed over their full span, so field/member
  changes surface in `diff` (closes #53) (#103).
- Guard reads `.runechoguardignore` from the actual git worktree root instead of
  the bare-repo enrolled container, fixing false positives in claudew/codexw-style
  worktree layouts (#119).
- `runecho-ir diff --since=""` and `map --since=""` are now distinguished from an
  omitted flag rather than silently treated the same (#110, #114).
- `locate` named lookups now search all symbol kinds, so a zero-match result is
  definitive rather than kind-scoped (#111).

### Fixed
- Six defects from a combined codegraph/runecho bug hunt, plus follow-on fixes for
  bare calls to imported names in the guard's pre-commit path (#79, #81, #82).
- Three silent false-negatives in the hallucination-detection path, and a batch of
  further guard fidelity fixes (multi-line defs, JS declarators, nested Go
  generics, `$`-prefixed bare-arrow false positives, Go interface method
  signatures misread as calls) (#108, #117, #123, #129, #130).
- E5 duplicate-symbol check: package-scoping and test-file exclusion (#115, #116).
- `normalizePath` idempotence bug (#104); `.mjs`/`.cjs` now recognized as JS files
  (#101); dropped bare `export *` re-exports now captured (#96).
- Concurrency-safe schema migration and `ResolveRepo` bare-root recovery
  (#121, #122).

### Security
- Red-team remediation sweep: parser DoS hardening, store permission fixes, guard
  input-handling hardening, and a follow-up hardening pass (#71, #127, #128).

## [0.6.0] — 2026-07-01

### Added
- Guard: non-call reference extraction — SCREAMING_SNAKE constant references and
  type annotations, widening the guard beyond bare calls (closes #56) (#58).
- Guard: dropped-import check flagging a removed import whose name is still
  referenced in-file (#59), with false-positive suppression for locally-rebound
  names (#60).
- Guard: E5 duplicate-symbol check, detecting same-named symbols redeclared in a
  file (#66), with package-scoping and fast-path fixes (#68).
- `SECURITY.md` — threat model and vulnerability-reporting process (#67).
- Pre-push tag-monotonicity hook, installable via `install.sh --hook-pre-push`
  (#63).
- Synthetic hallucination-reduction benchmark harness for the guard (#55).
- goreleaser-based release workflow — tagged pushes now publish prebuilt binaries
  for macOS/Linux/Windows plus checksums (#69).

### Fixed
- Multi-worktree `common_dir` resolution disambiguated, fixing cross-worktree
  repo lookup (closes #61) (#62).
- `internal/claims` symbol-ref extraction gained `const` for JS/TS parity with the
  guard's own extraction (#64).
- CI gofmt gate, `.gs` (Google Apps Script) doc coverage, and pre-push hook
  automation corrected (#65).

## [0.5.0] — 2026-06-28

First changelog-tracked release; establishes monotonic versioning and a build
version stamp. Notable recent changes folded into this baseline:

### Added
- Single-source build version (`internal/version`), stamped from `git describe`;
  `runecho-guard --version` reports it.
- Go parser extracts exported interface method signatures into Functions,
  qualified by type (`Reader.Read`), located and hashed.
- JS/TS parser captures `export type { … }` re-exports and
  `export type`/`interface`/`enum` declarations in Exports.
- Python: when a module declares no `__all__`, exports fall back to the
  best-practice no-underscore convention — top-level public functions/classes
  plus module-level `UPPER_CASE` constants. An explicit `__all__` (even empty)
  stays authoritative.
- Fuzz harnesses for the guard diff parser and the claims symbol extractor,
  matching the existing parser fuzzers.

### Changed
- IR generation is time-bounded by a context deadline (default 30s, applied when
  the caller sets none; the MCP oracle passes a per-request deadline), so a
  pathological repo or stalled filesystem can no longer hang the indexer. A walk
  that exceeds the deadline returns an error instead of blocking indefinitely.
  The CLI honors `RUNECHO_GENERATE_TIMEOUT` (a Go duration, or `off`/`none`/`0`
  to disable) to raise or remove the ceiling for a large/slow-filesystem repo.

### Fixed
- Documentation referenced a non-existent `runecho-ir index` subcommand and a
  stale guard-corpus count; both corrected.
