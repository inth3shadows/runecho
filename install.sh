#!/usr/bin/env bash
# RunEcho installer — builds the three truth-oracle binaries.
#
#   runecho-ir     low-level CLI: index, snapshot, diff, log, churn, verify,
#                  repo add|list|rm|reindex, backup
#   runecho-mcp    stdio MCP oracle server (structure/diff/hash/status/health)
#   runecho-guard  git pre-commit hook — blocks commits with unresolved symbols
#
# Usage:
#   bash install.sh            # build all three binaries to $BIN_DIR
#   bash install.sh --hook     # also install the GIT pre-commit hook in the cwd repo
#   bash install.sh --hook --force      # overwrite an existing pre-commit hook
#   bash install.sh --print-hook-config # print the Claude Code hook snippet
#                                      # (PreToolUse + PostToolUse; fallback —
#                                      #  the plugin is the preferred wiring)
#   bash install.sh --hook-pre-push     # install the tag-monotonicity pre-push hook
#                                        # (this repo's own release safety net, #51/#63)
#
# Two distinct integrations share the runecho-guard binary:
#   --hook               installs the git pre-commit variant (fires at `git commit`)
#   --print-hook-config  emits the Claude Code settings.json snippet for BOTH
#                        events (PreToolUse/--hook-mode decides; PostToolUse/
#                        --outcome-mode records the outcome and refreshes the
#                        IR), each firing on every Edit/Write/MultiEdit. This
#                        is the FALLBACK wiring for the primary, edit-time
#                        integration. The supported path is the plugin in
#                        plugins/runecho-guard/, installed with:
#                          /plugin marketplace add inth3shadows/runecho
#                          /plugin install runecho-guard@runecho
#                        Both routes must invoke the SAME matcher and flag; see
#                        plugins/runecho-guard/hooks/guard.sh.
#
# --hook-pre-push is unrelated to runecho-guard: it installs THIS repo's own
# githooks/pre-push (rejects a non-monotonic vX.Y.Z tag push) into the repo you
# invoke it from. Relevant to runecho maintainers/forks cutting tags, not to
# consumers of the oracle.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# Remember where the user invoked us: --hook targets the CALLER's repo, but the
# Go build below must run from the runecho source tree.
INVOKE_DIR="$(pwd)"
cd "$SCRIPT_DIR"

# Parse flags
INSTALL_HOOK=0
FORCE_HOOK=0
PRINT_HOOK_CONFIG=0
INSTALL_PRE_PUSH=0
for arg in "$@"; do
  case "$arg" in
    --hook)  INSTALL_HOOK=1 ;;
    --force) FORCE_HOOK=1 ;;
    --print-hook-config) PRINT_HOOK_CONFIG=1 ;;
    --hook-pre-push) INSTALL_PRE_PUSH=1 ;;
    *) echo "install.sh: unknown argument: $arg" >&2; exit 1 ;;
  esac
done

# Install target: ~/.local/bin (XDG default; on PATH for most setups).
BIN_DIR="${RUNECHO_BIN_DIR:-$HOME/.local/bin}"

# BIN_DIR is interpolated into a generated pre-commit hook below, so it has to be
# safe to embed in a shell script. cmd/runecho-ir/install.go single-quotes the
# equivalent path (shellQuote) for exactly this reason; rejecting the input here
# keeps the two installers on the same rule instead of letting one quietly drop
# it. Not an attack path — the operator sets their own install dir — but a path
# containing $, a backtick, or a quote would otherwise produce a silently broken
# hook that only shows up as a mysteriously absent guard.
case "$BIN_DIR" in
  *[\$\`\"\'\\]*|*$'\n'*)
    echo "install.sh: ERROR: RUNECHO_BIN_DIR contains a shell metacharacter: $BIN_DIR" >&2
    echo "  The generated git hook embeds this path; choose a directory without \$ \` \" ' \\ or newlines." >&2
    exit 1
    ;;
esac

mkdir -p "$BIN_DIR"

# Windows (Git Bash) needs an explicit .exe for native process spawners.
EXE=""
case "${OSTYPE:-}" in
  msys|cygwin) EXE=".exe" ;;
esac
[ -n "${WINDIR:-}" ] && EXE=".exe"

# --print-hook-config: emit the Claude Code hook snippet (both events) and exit.
# This is config-only (no build needed), so it short-circuits before the Go
# toolchain check — usable even on a box without Go to copy into settings.json.
# The matcher (Edit|Write|MultiEdit) and the --hook-mode / --outcome-mode
# invocations MUST match what cmd/runecho-guard/main.go reads, what the plugin's
# hooks.json wires, and what TECHNICAL.md documents.
# cmd/runecho-guard/hookwiring_test.go enforces that agreement.
if [ "$PRINT_HOOK_CONFIG" -eq 1 ]; then
  cat <<CFG
PREFERRED: install the plugin instead — it wires both hooks for you, uninstalls
cleanly, and needs no hand-merged JSON:

  /plugin marketplace add inth3shadows/runecho
  /plugin install runecho-guard@runecho

Otherwise, add this to your Claude Code settings.json (~/.claude/settings.json).
Merge it into any existing "hooks" object rather than replacing the file. BOTH
entries matter — see the note below:

  {
    "hooks": {
      "PreToolUse": [
        {
          "matcher": "Edit|Write|MultiEdit",
          "hooks": [
            { "type": "command", "command": "$BIN_DIR/runecho-guard$EXE --hook-mode", "timeout": 5 }
          ]
        }
      ],
      "PostToolUse": [
        {
          "matcher": "Edit|Write|MultiEdit",
          "hooks": [
            { "type": "command", "command": "$BIN_DIR/runecho-guard$EXE --outcome-mode", "timeout": 5 }
          ]
        }
      ]
    }
  }

PreToolUse is the guard. It reads the tool-call JSON on stdin and answers via
permissionDecision: unresolved symbols → "ask"; a clean check defers to the
normal permission flow. It never auto-approves and never exits nonzero. Disable
per-session with RUNECHO_GUARD_SKIP=1.

PostToolUse is not optional plumbing — omit it and two shipped features go
silently inert. It records whether you approved an ask, which is the join key
'runecho-ir fpreport' needs to compute an approval rate at all (without it every
ask is unrated and the report is empty), and it is also the E6 auto-fresh step
that re-indexes the file you just edited, so the next check sees symbols you
added moments ago instead of prompting about them. It never blocks, never alters
a tool result, and always exits 0.
CFG
  exit 0
fi

command -v go >/dev/null 2>&1 || { echo "install.sh: ERROR: Go toolchain not found (need Go 1.26+)." >&2; exit 1; }

# The Python and JS/TS symbol parsers use a pure-Go (CGO-free) tree-sitter
# runtime. Its grammar package can embed all ~206 grammars (~20MB); these build
# tags embed ONLY the languages runecho parses via AST: Python and
# JavaScript/TypeScript/TSX (~200 KiB total, ~1.3% of the binary). Go uses the
# stdlib go/ast, no grammar needed. Without these tags the JS/TS parser degrades
# to regex (names only, no per-symbol spans). runecho-guard does not import the
# parser, so the tags are a harmless no-op there. Build stays CGO-free; do not
# set CGO_ENABLED=1.
GRAMMAR_TAGS="grammar_subset grammar_subset_python grammar_subset_javascript grammar_subset_typescript grammar_subset_tsx grammar_subset_rust grammar_subset_ruby grammar_subset_bash"

# Stamp the version both binaries report (internal/version.Version) from the
# latest git tag. Outside a git checkout (tarball install, no tags) git describe
# fails and we fall back to "dev" — honest about being an unstamped build rather
# than asserting a release number.
#
# An explicit RUNECHO_VERSION wins, for builders that have the version but not
# the history: the Dockerfile receives it as a --build-arg because an image is
# built from a context copy with no tags, where git describe can only say "dev".
RUNECHO_VERSION="${RUNECHO_VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
VERSION_LDFLAGS="-X github.com/inth3shadows/runecho/internal/version.Version=$RUNECHO_VERSION"

# Built in a folder of this run's own beside the target, and moved into place once
# all three have built. They share one store, so new ones must not run next to old
# ones after a failure. A killed install leaves its folder for a later one to remove.
# -buildvcs=false: freshen builds in a temp dir, and a stray .git above it would
# otherwise fail the build. Nothing reads that stamp; the version is set above.
CMDS="runecho-mcp runecho-guard runecho-ir"
find "$BIN_DIR/" -maxdepth 1 -name '.runecho-new.*' -mmin +60 -exec rm -rf {} + 2>/dev/null || true
NEW_DIR="$(mktemp -d "$BIN_DIR/.runecho-new.XXXXXX")"
trap 'rm -rf "$NEW_DIR"' EXIT
for cmd in $CMDS; do
  echo "Building $cmd..."
  go build -buildvcs=false -tags "$GRAMMAR_TAGS" -ldflags "$VERSION_LDFLAGS" -o "$NEW_DIR/$cmd$EXE" "./cmd/$cmd"
done
# runecho-ir goes last: freshen retries until its version is new.
for cmd in $CMDS; do
  # Windows cannot replace a running .exe but can rename it, as `go build` does.
  if [ -n "$EXE" ] && [ -e "$BIN_DIR/$cmd$EXE" ]; then
    mv -f "$BIN_DIR/$cmd$EXE" "$BIN_DIR/$cmd$EXE~"
  fi
  mv -f "$NEW_DIR/$cmd$EXE" "$BIN_DIR/$cmd$EXE"
  echo "  Built: $BIN_DIR/$cmd$EXE"
done

echo ""
echo "RunEcho install complete. Central store lives at ~/.runecho/history.db."

case ":$PATH:" in
  *":$BIN_DIR:"*) ;;
  *) echo ""; echo "NOTE: $BIN_DIR is not on your PATH. Add it:"; echo "  export PATH=\"$BIN_DIR:\$PATH\"" ;;
esac

# --hook: install pre-commit hook in the repo the user invoked us FROM (not the
# runecho source tree we cd'd into for the build) — resolve via the invoke dir.
if [ "$INSTALL_HOOK" -eq 1 ]; then
  echo ""
  HOOK_DIR="$(git -C "$INVOKE_DIR" rev-parse --absolute-git-dir 2>/dev/null)" || {
    echo "install.sh: ERROR: --hook requires a git repository in the directory you ran it from." >&2
    exit 1
  }
  HOOK_DIR="$HOOK_DIR/hooks"
  HOOK_FILE="$HOOK_DIR/pre-commit"
  mkdir -p "$HOOK_DIR"

  # A pre-commit holding runecho's marked block (#443) is owned by
  # `runecho-ir install`, and may share the file with other tools' content —
  # rewriting it here would delete that content. Skip, even with --force.
  if [ -f "$HOOK_FILE" ] && grep -qxF '# >>> runecho >>>' "$HOOK_FILE" 2>/dev/null; then
    echo "Git pre-commit hook already managed by runecho-ir: $HOOK_FILE"
    echo "  Left untouched (it may hold other tools' hooks too). To update runecho's"
    echo "  block, run from that repo: runecho-ir install"
  else
    WANT_HOOK="#!/usr/bin/env bash
exec \"$BIN_DIR/runecho-guard$EXE\" \"\$@\""
    # Overwrite only a hook that is already exactly what we would write. Any
    # other content — another tool's lines, an older runecho path, a wrapper —
    # is refused (#443): this script cannot tell runecho's lines from someone
    # else's safely, and `runecho-ir install` can. A failed read compares
    # unequal, so the check fails closed.
    if [ -f "$HOOK_FILE" ] && [ "$FORCE_HOOK" -eq 0 ] && [ "$(cat "$HOOK_FILE" 2>/dev/null)" != "$WANT_HOOK" ]; then
      echo "install.sh: ERROR: $HOOK_FILE already exists with other content." >&2
      echo "  Run 'runecho-ir install' from that repo instead: it adds or updates" >&2
      echo "  runecho's part in place and keeps the rest. (--force overwrites the whole file.)" >&2
      exit 1
    fi

    printf '%s\n' "$WANT_HOOK" > "$HOOK_FILE"
    chmod +x "$HOOK_FILE"
    echo "Git pre-commit hook installed: $HOOK_FILE"
    echo "  NOTE: this is the GIT-COMMIT-TIME variant — it vets the staged diff at"
    echo "  'git commit'. For edit-time vetting inside Claude Code (the primary"
    echo "  integration), install the plugin: /plugin install runecho-guard@runecho"
    echo "  Bypass any commit with: RUNECHO_GUARD_SKIP=1 git commit ..."
  fi
fi

# --hook-pre-push: install THIS repo's own release-safety hook into the repo the
# user invoked us from. Hooks live in the git-common-dir (shared across all
# worktrees of a repo), never per-worktree, so this uses --git-common-dir rather
# than --hook's --absolute-git-dir.
if [ "$INSTALL_PRE_PUSH" -eq 1 ]; then
  echo ""
  COMMON_DIR="$(git -C "$INVOKE_DIR" rev-parse --git-common-dir 2>/dev/null)" || {
    echo "install.sh: ERROR: --hook-pre-push requires a git repository in the directory you ran it from." >&2
    exit 1
  }
  case "$COMMON_DIR" in
    /*) ;;
    *) COMMON_DIR="$INVOKE_DIR/$COMMON_DIR" ;;
  esac
  PP_HOOK_DIR="$COMMON_DIR/hooks"
  PP_HOOK_FILE="$PP_HOOK_DIR/pre-push"
  mkdir -p "$PP_HOOK_DIR"

  if [ -f "$PP_HOOK_FILE" ] && [ "$FORCE_HOOK" -eq 0 ]; then
    if ! grep -q "issue #51" "$PP_HOOK_FILE" 2>/dev/null; then
      echo "install.sh: ERROR: $PP_HOOK_FILE already exists and is not this repo's pre-push hook." >&2
      echo "  Use --force to overwrite, or inspect and integrate manually." >&2
      exit 1
    fi
  fi

  cp "$SCRIPT_DIR/githooks/pre-push" "$PP_HOOK_FILE"
  chmod +x "$PP_HOOK_FILE"
  echo "Pre-push tag-monotonicity hook installed: $PP_HOOK_FILE"
  echo "  Rejects a vX.Y.Z tag push that isn't semver-greater than the highest"
  echo "  existing tag (see issue #51). Only relevant if you cut releases here."
fi

if [[ ! -f "$HOME/Library/LaunchAgents/com.runecho.reindex.plist" ]] &&
   ! crontab -l 2>/dev/null | grep 'repo reindex .*--all.*# runecho' >/dev/null; then
  echo "Without the hourly reindex job, store upgrades require runecho-ir store upgrade."
fi

cat <<EOF

Quick start:
  runecho-ir repo add /path/to/repo     # enroll a repo
  runecho-ir repo reindex <name>        # build IR + snapshot
  runecho-ir repo list                  # see enrolled repos

Install the GIT pre-commit guard in a repo (commit-time):
  bash install.sh --hook                # run from the target repo's root
  # (installs into the repo you invoke it from; use the full path to install.sh)

Wire the Claude Code PreToolUse guard (edit-time — the primary integration):
  /plugin marketplace add inth3shadows/runecho   # supported path, no JSON to merge
  /plugin install runecho-guard@runecho
  bash install.sh --print-hook-config            # fallback: prints the snippet

(Maintainers/forks only) Guard release tags against non-monotonic pushes:
  bash install.sh --hook-pre-push       # run from the target repo's root

Register the oracle MCP server (manual — edits your agent config):
  # Claude Code:
  claude mcp add runecho -- "$BIN_DIR/runecho-mcp$EXE"
  # Codex (~/.codex/config.toml):
  #   [mcp_servers.runecho]
  #   command = "$BIN_DIR/runecho-mcp$EXE"
EOF
