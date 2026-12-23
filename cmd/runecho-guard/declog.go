package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/inth3shadows/runecho/internal/store"
	"github.com/inth3shadows/runecho/internal/version"
)

// decisionRecord is one JSONL line appended to decisions.jsonl.
// mode distinguishes Claude Code hook fires ("hook") from git pre-commit fires
// ("precommit"). decision is "ask" or "defer" in both modes — pre-commit blocks
// instead of asking, but keeping the same two-value enum lets log consumers
// correlate ask-rate across surfaces without schema forks. Hook mode also writes
// "deny" under RUNECHO_GUARD_POSTURE=deny (#528); a reader that handles only
// ask/defer silently drops those.
// symbols is only populated on ask (the flagged symbol names, across all ask
// categories: hallucination violations, dangling, dropped-import, and before
// #414 duplicate-symbol).
//
// learnSymbols is the HALLUCINATION-ORIGIN subset of symbols — the only names an
// approval may fold into the learned-allow store (recordApprovals). It exists
// because the learned-allow set feeds guard.Run's hallucination known-set: a name
// approved from a dangling/dropped-import ask does NOT mean "this reference
// legitimately resolves," so training the hallucination check on it would blind
// the guard to a later genuine hallucination of that same name. Only violations
// carry that "name resolves" meaning, so only they populate this field.
//
// GV is the guard BINARY version that wrote the record — distinct from V, which
// is the record SCHEMA version and has always been 1. Without it, an aggregate
// over any window longer than the gap between two installs silently pools the
// behaviour of different programs: measured on the real log, a 30-day window
// reported a 70% approval rate while the trailing 2 days reported 19%, because
// the installed binary had been six releases stale (#207). Records written
// before this field existed carry no version and are reported as "unknown"
// rather than being attributed to whatever is installed now.
type decisionRecord struct {
	V            int      `json:"v"`
	GV           string   `json:"gv,omitempty"`
	TS           string   `json:"ts"`
	Mode         string   `json:"mode"`
	Repo         string   `json:"repo,omitempty"`
	File         string   `json:"file,omitempty"`
	Lang         string   `json:"lang,omitempty"`
	Decision     string   `json:"decision"`
	Reason       string   `json:"reason"`
	Symbols      []string `json:"symbols,omitempty"`
	LearnSymbols []string `json:"learn_symbols,omitempty"`
	// ClaimSymbols is check name -> the flagged symbols on this record whose
	// claim fpaudit's dated git oracle can actually judge (#393). It answers a
	// DIFFERENT question from LearnSymbols and must not be conflated with it:
	//
	//   learn_symbols — what an APPROVAL licenses. Narrow on purpose, because it
	//     feeds guard.Run's known-set; a wrong entry blinds a later check.
	//   claim_symbols — what the CHECK ASSERTED. The oracle consults no human
	//     judgement at all, so an ask being contract-merged (which zeroes
	//     learn_symbols) says nothing about whether the name resolved, and such
	//     records DO populate this field.
	//
	// Keyed by check rather than flat because two checks can fire on one edit and
	// make different claims about the same name — and because the oracle asks a
	// different dated question per check (see guardstats.claimScope). Only checks
	// whose assertion the oracle can match appear here:
	//
	//   violations  — "resolves nowhere in the repo"           (repo-scoped)
	//   file-scope  — "not reachable in THIS file"             (file-scoped)
	//   lint        — ruff F821 "undefined name", ident parsed  (file-scoped:
	//                 pyflakes asks about this file's scopes, not the repo's)
	//
	// Deliberately absent, and the reason is not an oversight in each case:
	// call-shape flags a callee that resolves BY CONSTRUCTION ("the symbol
	// resolves but the call does not match it"), duplicate-symbol/dangling/
	// dropped-import flag names that ARE defined, lint F811 is the duplicate
	// shape, and qualified asserts package membership — which the oracle cannot
	// ask, since it strips the qualifier. Recording any of them would score every
	// correct catch as a false positive, which is the bug guardstats.VerdictNA
	// was created to fix.
	//
	// NOT `omitempty`, and that is load-bearing: encoding/json omits an EMPTY
	// map, so with it the "this ask made no rateable claim" state could not be
	// written down at all — every call-shape/dangling ask would read
	// back nil and be misfiled as a record written before this field existed.
	// Measured on the live log before the fix: 207 of 1,120 hook asks (18.5%)
	// would have landed in that bucket, and it would have GROWN with every new
	// ask rather than shrinking. logDecision normalises nil to an empty map on
	// every hook-mode ask so the three states stay distinguishable:
	//
	//	absent  — a guard older than #393 wrote this record
	//	{}      — this guard, and no check made a rateable claim
	//	{...}   — this guard, and these are the claims
	ClaimSymbols map[string][]string `json:"claim_symbols"`
	// contract/contractHash are set only on an edit-scope contract ask (#12 D2).
	// The hash is the contract's content hash AT ACTIVATION, not its hash now:
	// that is what makes an ask replayable against the exact text that produced
	// it, and a contract edited mid-session would otherwise leave a log entry
	// nothing can be checked against. Deliberately NOT carried onto the outcome
	// record by logOutcomeForFile — approving an out-of-scope edit says the edit
	// was fine, never that the scope should widen, and there is no learned-allow
	// analogue here on purpose (a scope that trains itself wider is not a scope).
	// The once-per-binding memo (#209, contractonce.go) is not one either:
	// learned-allow widens what the guard BELIEVES, repo-wide and for every
	// session; the memo widens nothing — it stops one session re-asking one
	// question it already answered, for one file, under one activation. It reads
	// these two fields off the ASK record, which is why they need not ride on
	// the outcome.
	Contract     string `json:"contract,omitempty"`
	ContractHash string `json:"contract_hash,omitempty"`
	// Suppressed names the checks that fired on this edit and were silenced
	// before rendering — today only "contract", when the once-per-binding memo
	// (#209, contractonce.go) says this session already approved an edit to this
	// file under this activation. Contract/ContractHash are stamped alongside it,
	// so a suppressed repeat is attributable to its binding even though the
	// record itself is a defer (or a fact-check ask). Generic by design:
	// learned-allow suppressions are invisible in the log today and could adopt
	// it. Absent when nothing was suppressed.
	Suppressed []string `json:"suppressed,omitempty"`
	// ContractSession is contractSessionTag of the session a contract ask was
	// raised in. Set on contract asks only; the once-per-binding memo requires
	// it to match the approving outcome's session, so one session can never
	// record an answer from another session's ask. Absent on records from older
	// guards, which therefore record no memo (the fail-safe direction).
	ContractSession string `json:"contract_session,omitempty"`
	// Edit is a fingerprint of the tool call's edit content (see
	// editFingerprint), stamped on ask records so the matching PostToolUse
	// outcome can be joined precisely instead of by a (file, time-window) guess
	// — see #300 and the join-basis comment on recentUnrecordedAsk. Empty on
	// records written by older guards and on pre-commit asks, which have no
	// outcome to join.
	Edit string `json:"edit,omitempty"`
	// Join records which track matched an outcome to its ask: "edit" (fingerprint,
	// precise) or "window" (the file+time guess, taken since #461 only when the
	// ask or the outcome has no fingerprint). Outcome records only. A diagnostic,
	// not a policy input. It does NOT reveal a PreToolUse/PostToolUse fingerprint
	// mismatch: that used to surface as a "window" row carrying a fingerprint,
	// and since #461 it writes no outcome at all. What it leaves instead is an
	// "unjoined" record (#464, see logOutcomeForFile): mode "outcome", reason
	// "fingerprint-mismatch", the outcome's fingerprint in Edit, the passed-over
	// ask's in AskEdit, no symbols. One is written when a fingerprinted outcome
	// joins nothing and the last PreToolUse record on the file that the session
	// filter admits is an in-window ask whose fingerprint differs: the outcome
	// followed that ask with no PreToolUse of its own in between. It is evidence
	// of a mismatch, not proof and not a count. An edit whose own PreToolUse
	// left no record on the file (a timeout, a panic, a payload that did not
	// parse) leaves the same record; a mismatch approved more than
	// maxOutcomeAge after its ask, or with another PreToolUse on the file in
	// between (parallel tool calls, a subagent), leaves none.
	Join string `json:"join,omitempty"`
	// AskEdit is, on an "unjoined" record only, the fingerprint of the ask that
	// was passed over (#464). It ties the trace to its ask: an ask that later
	// gets an edit-joined outcome was answered by its own edit, so the unjoined
	// edit was a different one; an ask that never does is the candidate
	// mismatch. It is also the dedupe key — one trace per passed-over ask.
	AskEdit string `json:"ask_edit,omitempty"`
	// Checks is checkStatusMap(results) (#333): check name -> "ok"/"violation"/
	// "unknown"/"skipped", for every check that ran to a verdict for this edit.
	// Populated on hook-mode ask and defer records and on pre-commit ask
	// records — everywhere results is fully built before logDecision is called.
	// Empty/absent on the four early-return defer paths (parse-fail,
	// empty-input, bad-path, unknown-lang) and on outcome records, where no
	// results slice exists to project. This is the field #333's dogfood window
	// found missing: without it, "zero lint asks in four days" is indistinguishable
	// from "the lint check never ran once" — Verdict/VerdictSkipped were built
	// in memory (checkresult.go) and discarded every time. Read back via
	// guardstats.Decision.Checks / guardstats.FPStats.CheckRuns.
	Checks map[string]string `json:"checks,omitempty"`
	// CheckReasons is checkReasonMap(results) (#359): check name -> the reason
	// its verdict is Unknown or Skipped ("shadowed-qualifier",
	// "name-known-elsewhere", "oversized-pre-edit-file", "no-module-path", …).
	// Present only for the checks that recorded one, so it is absent entirely on
	// an edit where every check ran to a verdict.
	//
	// Checks alone says a check abstained; this says why, which is the
	// difference between "var-type never adjudicates anything" and knowing WHICH
	// gate is eating it. Written alongside Checks on the same records, and read
	// back via guardstats.Decision.CheckReasons.
	CheckReasons map[string]string `json:"check_reasons,omitempty"`
	// Session is contractSessionTag of the Claude Code session the hook fired in,
	// stamped by logDecision on EVERY record a hook process writes — asks,
	// defers, outcomes and e6 refreshes alike. It exists so "was the callee
	// written later in the same session" is answerable from the log: before it,
	// 0 of 49,682 records carried a session, and every premature-latency number
	// was commit-time (#329's known gap). Defers need it as much as asks do — the
	// later edit that defines a flagged symbol is usually a defer.
	//
	// Each record carries the session of the fire that WROTE it; an outcome's is
	// the PostToolUse session. recentUnrecordedAsk's fingerprint track does not
	// consult a session, so two sessions making the byte-identical edit can
	// still leave an outcome whose session differs from its ask's. Its window
	// track does (#459): it skips an ask known to be another session's. An ask
	// or an outcome with no session is not filtered there. Group flagged symbols
	// by the ASK's session, never the outcome's.
	//
	// Hashed, like ContractSession and for the same reason (the tag joins; the
	// raw id is of no use to a report). A main-thread transcript is still
	// findable from it: its filename is <session id>.jsonl, so hash the name
	// without the extension. Subagent transcripts sit beside it under
	// <session id>/subagents/, and a subagent's PreToolUse fire carries the
	// PARENT session's id (one live probe, 2026-10-06, Claude Code 2.1.291), so
	// subagent edits group under the parent's tag. Not verified: whether the
	// PreToolUse and PostToolUse fires of one call carry the same id, or whether
	// a resumed session keeps its id — settle both on live records before
	// reading "same session" off this field. Deliberately a
	// SEPARATE field from ContractSession, which is set on contract asks only
	// and whose absence the once-per-binding memo reads as "record no memo".
	//
	// Absent on pre-commit records, on a payload that carried no session_id, on
	// a parse-fail record, on a timeout or panic record written before the
	// payload was decoded, and on every record from an older guard.
	Session string `json:"session,omitempty"`
	// Model is the model that issued the tool call (#529), read from the
	// newest assistant entry of the session's transcript — or, for a subagent's
	// call, the subagent's own transcript (see modelTranscriptPath). Stamped by
	// logDecision on every record a hook process writes, like Session, so
	// fpaudit can split verdicts by model. Absent on pre-commit records (no
	// model is involved), when the transcript or its model could not be read,
	// and on every record from an older guard: absent means "unrecorded",
	// never "no model".
	Model string `json:"model,omitempty"`
	// Call is contractSessionTag of the payload's tool_use_id (#467): the
	// identity of the tool call that wrote the record, stamped by logDecision
	// on every record a hook process writes, like Session. Telemetry only for
	// now — nothing joins on it until a live install shows the PreToolUse and
	// PostToolUse fires of one call carry the same id. Hashed for Session's
	// reason: the tag joins, the raw id is of no use to a report. Absent on
	// pre-commit records, on a payload without tool_use_id, on parse-fail and
	// pre-decode timeout records, and on every record from an older guard.
	Call string `json:"call,omitempty"`
	// Host is "cursor" on a hook record written while serving a Cursor
	// payload (#543), so its default denies can be told apart from a chosen
	// RUNECHO_GUARD_POSTURE=deny. Absent for Claude Code and pre-commit.
	Host string `json:"host,omitempty"`
	// Step is where refreshIRForFile was when an outcome-mode run hit
	// guardTimeout (#580): "resolve", "lock-wait", "load", "parse", "save",
	// "roll" or "close". File is set with it. Both are absent when the hook stalled before
	// the refresh began, on every other record, and on records from an older
	// guard. A PreToolUse timeout never carries either: contractAskStillStands
	// reads a file-less one as "an unknown edit may have answered this ask".
	Step string `json:"step,omitempty"`
}

// refreshPoint is the file being refreshed and the step the refresh is in.
type refreshPoint struct{ file, step string }

// refreshAt is kept outside refreshIRForFile because a timeout abandons that
// call: deferOnPanic logs from the parent goroutine while it may still be
// running, hence atomic. Nil when no refresh has started.
var refreshAt atomic.Pointer[refreshPoint]

// refreshStepHook, when set, is called at each step. Nil outside tests.
var refreshStepHook func(step string)

func setRefreshStep(file, step string) {
	refreshAt.Store(&refreshPoint{file: file, step: step})
	if refreshStepHook != nil {
		refreshStepHook(step)
	}
}

// decisionSession is the session tag logDecision stamps on records that do not
// set one. One funnel rather than seventeen call sites, for the reason
// ClaimSymbols is normalised in logDecision: a site can forget, a funnel
// cannot. Process-wide because a hook process serves exactly one tool call.
// Atomic because deferOnPanic's timeout branch logs from the parent goroutine
// while the hook body, which sets this, may still be running.
var decisionSession atomic.Pointer[string]

// decisionCall is decisionSession's counterpart for the tool-call tag (#467).
var decisionCall atomic.Pointer[string]

// setDecisionCall records the tool call of the hook payload being served.
// Called with "" before the payload is decoded, like setDecisionSession.
func setDecisionCall(toolUseID string) {
	tag := contractSessionTag(toolUseID)
	decisionCall.Store(&tag)
}

// setDecisionSession records the session of the hook payload being served.
// Called with "" before the payload is decoded so a parse-fail record (and, in
// tests, a second hook run in one process) never inherits an earlier session.
func setDecisionSession(sessionID string) {
	tag := contractSessionTag(sessionID)
	decisionSession.Store(&tag)
}

// editFingerprint returns a 12-hex-character fingerprint of a tool call's edit
// content, hashing the extracted hookEdit fields rather than raw JSON bytes so
// the same edit fingerprints identically whether it was parsed from the
// PreToolUse payload (ask side) or the differently-shaped PostToolUse payload
// (outcome side) — key order and whitespace are not stable across the two.
// Empty ToolName (no edit content at all, e.g. a pre-commit ask) returns "".
func editFingerprint(e hookEdit) string {
	if e.ToolName == "" {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(e.ToolName))
	h.Write([]byte{0})
	h.Write([]byte(e.OldString))
	h.Write([]byte{0})
	h.Write([]byte(e.NewString))
	h.Write([]byte{0})
	h.Write([]byte(e.Content))
	h.Write([]byte{0})
	for _, op := range e.Edits {
		h.Write([]byte(op.OldString))
		h.Write([]byte{0})
		h.Write([]byte(op.NewString))
		h.Write([]byte{0})
	}
	// shortHash (contract.go) is the same 12-char truncation convention this
	// repo already uses for a display hash — reusing it keeps "12 is the
	// truncation length" defined in one place instead of two that could drift.
	return shortHash(hex.EncodeToString(h.Sum(nil)))
}

// logDecision appends one JSONL line to <storeDir>/decisions.jsonl.
//
// Why fail-open and why after the response: the log is observability, not
// correctness. A write error (disk full, bad RUNECHO_HOME, permission) must
// never alter the hook's decision, output, or exit code. Callers write their
// JSON response to out (or to stderr for pre-commit) before calling logDecision,
// so the append cannot touch the latency budget of the decision itself.
// All errors from this function are silently discarded by design.
func logDecision(rec decisionRecord) {
	dir, err := runechoDir()
	if err != nil {
		return
	}
	rec.V = 1
	// Every hook-mode ask carries claim_symbols, even when empty — see
	// ClaimSymbols on decisionRecord for why absent and empty must stay
	// distinguishable. Normalised HERE rather than at each of the four ask sites
	// for the same reason ClaimScope is a required parameter rather than a second
	// oracle method: a site can forget, one funnel cannot. Restricted to hook-mode
	// asks because that is the only shape fpaudit judges — stamping a defer or a
	// pre-commit record would add a field no reader consults.
	// Under RUNECHO_GUARD_POSTURE=deny the hook emitted deny, not ask (#528), so
	// the record says so: a deny has no PostToolUse outcome, and the outcome
	// join and the reports treat it differently. One funnel, as above.
	if rec.Mode == "hook" {
		st := currentPosture()
		if rec.Decision == "ask" && st.posture == "deny" {
			rec.Decision = "deny"
		}
		if st.cursor {
			rec.Host = "cursor"
		}
	}
	if rec.Mode == "hook" && (rec.Decision == "ask" || rec.Decision == "deny") && rec.ClaimSymbols == nil {
		rec.ClaimSymbols = map[string][]string{}
	}
	// Always overwrite: the writing binary's own version is the only value that
	// can be true here, so a caller-supplied GV would only ever be wrong.
	// Canonical so an install.sh build (v0.17.4) and a goreleaser build (0.17.4)
	// of the SAME release stamp one label, not two (#233).
	rec.GV = version.Canonical(version.Version)
	if rec.Session == "" {
		if tag := decisionSession.Load(); tag != nil {
			rec.Session = *tag
		}
	}
	if rec.Call == "" {
		if tag := decisionCall.Load(); tag != nil {
			rec.Call = *tag
		}
	}
	if rec.Model == "" {
		if m := decisionModel.Load(); m != nil {
			if modelAbandoned.Load() {
				rec.Model = m.peek()
			} else {
				rec.Model = m.get()
			}
		}
	}
	if rec.TS == "" {
		rec.TS = time.Now().UTC().Format(time.RFC3339)
	}

	line, err := json.Marshal(rec)
	if err != nil {
		return
	}

	path := filepath.Join(dir, "decisions.jsonl")
	// 0600: the decision log records repo paths, filenames, and symbol names;
	// keep it owner-only (defense-in-depth alongside the 0700 store dir).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()

	// O_APPEND single-write: on Linux, a write(2) to an O_APPEND regular file is
	// atomic with no documented byte ceiling (PIPE_BUF is a pipe/FIFO guarantee,
	// not a regular-file one); it holds in practice for single-page JSONL records
	// like these. No additional locking is needed for this use case.
	_, _ = f.Write(append(line, '\n'))
}

// e6debug appends one E6 auto-refresh trace record to decisions.jsonl, but only
// when RUNECHO_DEBUG=1. The E6 refresh path (refreshIRForFile) is otherwise
// fully silent and fail-open by design, which makes it un-dogfoodable: "no
// complaints" is indistinguishable from "never ran" or "failed silently every
// time". This opt-in trace records which branch the refresh took (refreshed,
// unchanged, no-repo, or a specific failure token) so a dogfood session can
// confirm the feature actually fires and rolls the auto snapshot. It is gated
// (not always-on) so the normal hot path writes nothing extra and the decision
// log stays clean for its primary consumer (the C3 learned-allow analysis).
// outcome is a short token, not free text, so the log stays greppable.
func e6debug(file, outcome string) {
	if os.Getenv("RUNECHO_DEBUG") != "1" {
		return
	}
	logDecision(decisionRecord{Mode: "e6", File: file, Decision: "refresh", Reason: outcome})
}

const (
	maxOutcomeAge = 5 * time.Minute
	// maxKeyedOutcomeAge bounds the fingerprint-join track (#300). It exists only
	// to bound hash reuse (an agent re-issuing a byte-identical edit days apart);
	// the fingerprint itself carries the precision, unlike the window track's
	// (file, time) guess. 24h is a judgment call, not a measured optimum: the one
	// real case that motivated this (#300) was 1h45m, and the ask-to-outcome
	// latency distribution observed on the live log is censored at the OLD
	// maxOutcomeAge-derived read window, so any number derived from current data
	// is a lower bound by construction. Keep this equal to
	// guardstats.KeyedOutcomeJoinWindow — declog_window_test.go asserts it.
	maxKeyedOutcomeAge = 24 * time.Hour
	// maxOutcomeReadBytes bounds how far back recentUnrecordedAsk reads. 1 MiB is
	// ~4,700 records — hours at peak logged volume, days at median — versus the
	// old 64 KiB (~500 records, ~15 min at peak: too narrow to ever reach a
	// maxKeyedOutcomeAge-old ask on a busy log). A busy-enough log can still miss
	// an ask older than this window; that is now a bounded, documented gap
	// instead of a silent 5-minute cliff.
	maxOutcomeReadBytes = int64(1 << 20)
)

// logOutcomeForFile appends an approved-outcome record if decisions.jsonl holds
// an ask on file that this outcome answers (scanRecentAsk decides). When none
// does, it writes nothing, or an "unjoined" trace if an ask was passed over for
// its fingerprint (#464). No-ops silently on any I/O error.
//
// C3 enrichment: the ask record carries the violating Symbols (and Repo); copy
// them forward onto the outcome record so a later analysis (or recordApprovals
// below) can attribute the approval to specific symbols without re-joining the
// log. When the learned-allow feature is enabled, the approval is also folded
// into the per-repo learned-allow store.
// The dedupe below is a read-check-write across two calls, and logDecision is
// deliberately lock-free O_APPEND — so without serialization two hooks firing
// for the SAME edit can both read "no outcome yet" and both write one. Measured
// at 5 duplicates in 30 trials with two concurrent --outcome-mode processes,
// which is exactly the user-settings + project-settings wiring.
//
// Same primitive and same reasoning as recordApprovals one function below. The
// two locks are distinct files and only this function takes both, always in this
// order, so they cannot deadlock. recordApprovals is called AFTER the lock is
// released, and only when this process actually wrote the record — otherwise a
// suppressed duplicate would still train learned-allow, which is the half of the
// double-count that matters most (it halves the effective approval threshold).
//
// Honest scope: store.WithFileLock is fail-open (runs unlocked if the lock can't
// be taken) and a no-op on non-Unix. So this closes the race on Unix and remains
// best-effort elsewhere — it is not an absolute guarantee, and the comments and
// docs must not claim one.
//
// sessionID and permissionMode come from the PostToolUse payload. Both feed the
// contract once-per-binding memo (#209, contractonce.go), where "" records no
// memo — the fail-safe direction. sessionID also makes the window join skip
// asks known to be another session's (#459, windowSessionMatch), and there ""
// is the PERMISSIVE value: it admits every ask on the file.
func logOutcomeForFile(file, editHash, sessionID, permissionMode string) {
	dir, err := runechoDir()
	if err != nil {
		return
	}

	var ask decisionRecord
	var askJoin string
	var askStands bool
	var wrote bool
	store.WithFileLock(filepath.Join(dir, "decisions.jsonl.lock"), func() {
		res := scanRecentAsk(filepath.Join(dir, "decisions.jsonl"), file, editHash, contractSessionTag(sessionID))
		rec, join := res.rec, res.join
		if join == "" {
			// Nothing joined. If an ask was passed over only because its fingerprint
			// differs, leave a trace (#464): since #461 that case writes no outcome,
			// so a real PreToolUse/PostToolUse fingerprint mismatch would otherwise be
			// indistinguishable from a denial. It carries no symbols and trains
			// nothing. mode is "outcome", not "hook": contractAskStillStands reads a
			// later hook record on the file as answering the ask.
			if res.unjoined {
				logDecision(decisionRecord{
					Mode:     "outcome",
					Repo:     res.passed.Repo,
					File:     file,
					Lang:     res.passed.Lang,
					Decision: "unjoined",
					Reason:   "fingerprint-mismatch",
					Edit:     editHash,
					AskEdit:  res.passed.Edit,
				})
			}
			return
		}
		logDecision(decisionRecord{
			Mode:         "hook",
			Repo:         rec.Repo,
			File:         file,
			Lang:         rec.Lang,
			Decision:     "outcome",
			Reason:       "approved",
			Symbols:      rec.Symbols,
			LearnSymbols: rec.LearnSymbols,
			ClaimSymbols: rec.ClaimSymbols,
			Edit:         editHash,
			Join:         join,
		})
		ask, askJoin, wrote = rec, join, true
		// Decided under the lock, against the same log the join just read — see
		// contractAskStillStands for the denied-then-retried sequence it closes.
		askStands = join == "edit" && rec.Contract != "" &&
			rec.ContractSession != "" && rec.ContractSession == contractSessionTag(sessionID) &&
			contractAskStillStands(filepath.Join(dir, "decisions.jsonl"), rec, file, editHash)
	})
	if !wrote {
		return
	}

	// Train learned-allow only on the hallucination-origin subset — see the
	// LearnSymbols doc on decisionRecord for why dangling/dropped-import
	// approvals must not populate the hallucination known-set. Records written
	// before this field existed have a nil LearnSymbols, so they simply train
	// nothing (fail-safe: under-trains rather than mis-trains).
	recordApprovals(dir, ask.Repo, ask.LearnSymbols, time.Now())

	// The contract half of an approved ask answers a path-only question, so it
	// is answered whatever else the ask was about — merged asks included. Only
	// on the fingerprint join: a window-guessed pairing might attribute an
	// approval to the wrong edit, and a memo written from a guess would suppress
	// an ask nobody answered. At worst the strict join asks once more.
	if askJoin == "edit" && askStands && humanApproval(permissionMode) {
		recordContractApproval(dir, sessionID, ask.ContractHash, filepath.Clean(file), time.Now())
	}
}

// scanRecentAsk finds the MOST RECENT "ask" record for file in
// decisions.jsonl that has NOT already had an outcome recorded against it, plus
// which join basis found it ("edit" or "window", for the Join field). Reads
// only the tail of the file to keep the hot path fast. The full record is
// returned (not just a bool) so callers can copy its Symbols/Repo forward onto
// the outcome record.
//
// Two join tracks run in the same pass, and the hash track always wins when it
// finds anything (#300):
//
//   - hash track — the latest ask whose Edit fingerprint equals editHash,
//     within maxKeyedOutcomeAge. Precise: it identifies THIS edit regardless of
//     how long the human took to decide, which is the whole point — a
//     5-minute cutoff was silently discarding every outcome recorded after a
//     considered (rather than reflex) approval.
//   - window track — latest ask for this file within maxOutcomeAge. A guess,
//     so it is taken only when the fingerprints cannot be compared: the ask
//     carries no Edit (an older guard wrote it) or the caller has no editHash
//     (editHash == ""). When both carry one and they differ, the outcome is a
//     different edit and THAT ask is not joined (#461); before that, a clean
//     second edit to the file was recorded as the approval of a pending or
//     denied ask, and the asked edit then approved it again by fingerprint.
//     A skipped ask is passed over, not a stop: the match stays on an older
//     in-window ask with no fingerprint, if the log holds one.
//     An ASK also takes part only if windowSessionMatch admits it (#459), so an
//     outcome that carries a session is not recorded as the approval of an ask
//     known to be another session's. OUTCOMES are deliberately not filtered:
//     any outcome on the file after the ask closes it, whoever wrote it. An
//     outcome-side filter was tried and rejected — a session-less ask matches
//     every session, so each session's outcome was invisible to the next and
//     one ask was approved once per session.
//
// session is contractSessionTag of the PostToolUse session, "" when the payload
// carried none — and "" admits every ask, so it switches the filter off. Only
// the window track's ask test reads it.
//
// When nothing joins, passed and unjoined report an ask passed over only
// because both sides carry a fingerprint and they differ (#464). It must be the
// LAST PreToolUse record on the file the session filter admits: a later ask or
// hook-mode defer means the outcome belongs to a later tool call. And it must
// not be accounted for already, by a later outcome carrying its fingerprint or
// none, or by an "unjoined" record naming it (AskEdit). No trace either when an
// outcome carrying editHash is already in the log. The caller writes the trace;
// this function only reads.
//
// The "unrecorded" half of each track exists because a single edit can fire the
// PostToolUse hook more than once. Claude Code merges hooks from the plugin,
// the user's settings.json and the project's settings.json, and runs EVERY
// matching entry; the plugin invokes `guard.sh --outcome-mode` while a
// hand-merged snippet invokes `runecho-guard --outcome-mode`, so the command
// strings differ and no dedupe upstream is even possible. Both are documented
// wirings, so a user with two of them configured is following instructions,
// not misconfiguring.
//
// Without this check each fire appends its own outcome record for one real
// approval, and both consumers are corrupted rather than merely noisy:
//
//   - recordApprovals does e.Count++ per fire, so RUNECHO_GUARD_LEARN reaches
//     its two-approval threshold on a SINGLE approval — an auto-allow that
//     trains twice as fast as designed.
//   - fpreport's `consumed` map is keyed per OUTCOME, not per ask (see the note
//     at internal/guardstats/fpreport.go:341), so a surplus outcome is claimed
//     by a later, genuinely-unapproved ask on the same file. The approval rate
//     comes out INFLATED — silently wrong rather than obviously empty, which is
//     worse than the missing-recorder bug that made it empty.
//
// The hash track's "already recorded" check requires an EXACT Edit match, not
// "editHash or empty" — an earlier version treated any same-file outcome with
// no Edit as proof of that, on the reasoning that an unattributable outcome
// (older guard, or a caller that passed no editHash) must be assumed to be
// ours. That reasoning holds for a SINGLE ask in flight, but breaks the moment
// two asks for the same file carry different hashes within the read window: an
// unrelated empty-Edit outcome (meant for the OTHER ask, or genuinely
// unattributable) would falsely close whichever ask is currently hash-matched,
// silently dropping its real, later approval — exactly the #300 failure this
// function exists to fix. A genuine double-fire for the SAME edit always
// recomputes the SAME non-empty hash (editFingerprint is deterministic over
// the same tool_input), so requiring an exact match still dedupes it; it is
// the window track below that remains the fallback for records an older guard
// wrote with no Edit at all.
//
// Ordering is what makes the single pass correct for each track independently.
// The log is append-ordered, so resetting a track's recorded flag on each
// newly-seen matching ask means an outcome only suppresses the ask it FOLLOWS —
// an outcome for a previous edit cannot mask a genuine new ask.
func scanRecentAsk(path, file, editHash, session string) (res askScan) {
	f, err := os.Open(path)
	if err != nil {
		return res
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return res
	}
	offset := stat.Size() - maxOutcomeReadBytes
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return res
	}

	windowCutoff := time.Now().UTC().Add(-maxOutcomeAge)
	keyedCutoff := time.Now().UTC().Add(-maxKeyedOutcomeAge)

	var hashMatch, winMatch, passedAsk decisionRecord
	var hashFound, winFound, hashRecorded, winRecorded bool
	// passedFound: an in-window ask the session filter admits was passed over
	// only because its fingerprint differs from the outcome's. passedClosed:
	// something after it accounts for it — see the three arms that set it below.
	var passedFound, passedClosed bool

	// needle is the JSON-encoded form of file, so the prefilter below matches
	// exactly what rec.File would decode to without unmarshalling every line —
	// this repo's decision log runs to hundreds of records at peak volume per
	// hour, and most lines are for other files.
	needleBytes, _ := json.Marshal(file)
	needle := string(needleBytes)

	r := bufio.NewReader(f)
	for {
		// bufio.Reader.ReadString, not bufio.Scanner: a single oversized line
		// (a pre-commit ask can carry hundreds of symbols) makes Scanner.Scan
		// return false forever and silently truncates every record after it —
		// see internal/guardstats/guardstats.go for the same fix applied there,
		// and docs/focus-hunt-2026-07-04-candidate-bugs.md for the hazard. The
		// 16x wider read window here makes hitting it 16x likelier, so it must
		// be fixed in the same change that widens maxOutcomeReadBytes.
		line, readErr := r.ReadString('\n')
		if len(line) > 0 && !strings.Contains(line, needle) {
			if readErr != nil {
				break
			}
			continue
		}
		var cur decisionRecord
		if len(line) > 0 && json.Unmarshal([]byte(line), &cur) == nil && cur.File == file {
			switch cur.Decision {
			case "ask":
				ts, tsErr := time.Parse(time.RFC3339, cur.TS)
				if tsErr == nil {
					if editHash != "" && cur.Edit == editHash && ts.After(keyedCutoff) {
						hashMatch, hashFound, hashRecorded = cur, true, false
					}
					if ts.After(windowCutoff) && windowSessionMatch(cur.Session, session) {
						if cur.Edit == "" || editHash == "" {
							winMatch, winFound, winRecorded = cur, true, false
						}
						// Every admitted ask is a later PreToolUse on the file, so it
						// supersedes whatever was passed over before it. It becomes the
						// passed-over ask itself only if the fingerprints can be compared
						// and differ.
						passedAsk, passedClosed = cur, false
						passedFound = cur.Edit != "" && editHash != "" && cur.Edit != editHash
					}
				}
			case "defer", "deny":
				// A deny is never a join candidate: its tool call never ran, so no
				// PostToolUse belongs to it, and admitting it would let a later edit's
				// approval train learned-allow on the very symbols it blocked (#528).
				// Like a defer it is a later PreToolUse on the file that did not ask. The outcome being
				// joined belongs to that call (or a later one), not to the ask before
				// it: a clean edit after a denied ask, not a fingerprint mismatch. A
				// genuine mismatch has nothing between its ask and its outcome.
				if cur.Mode == "hook" && windowSessionMatch(cur.Session, session) {
					passedClosed = true
				}
			case "outcome":
				if editHash != "" && cur.Edit == editHash {
					hashRecorded = true
				}
				winRecorded = true
				// Only an outcome that could be the passed-over ask's own closes it:
				// one with that ask's fingerprint, or one with none to compare. An
				// outcome carrying another fingerprint answered another ask (possibly
				// another session's), and letting it close this one would hide the
				// very mismatch the trace exists to show.
				if passedFound && (cur.Edit == "" || cur.Edit == passedAsk.Edit) {
					passedClosed = true
				}
			case "unjoined":
				// One trace per passed-over ask, however many different edits follow
				// it inside the window, and however many times one PostToolUse fires.
				if passedFound && cur.AskEdit == passedAsk.Edit {
					passedClosed = true
				}
			}
		}
		if readErr != nil {
			break
		}
	}

	if hashFound {
		if hashRecorded {
			return res
		}
		return askScan{rec: hashMatch, join: "edit"}
	}
	if winFound && !winRecorded {
		return askScan{rec: winMatch, join: "window"}
	}
	// hashRecorded without hashFound: an outcome carrying this very fingerprint
	// is already in the log — a repeat fire of a PostToolUse that joined by
	// window, or the identical edit re-applied. Not a mismatch, so no trace.
	if passedFound && !passedClosed && !hashRecorded {
		return askScan{passed: passedAsk, unjoined: true}
	}
	return res
}

// askScan is what scanRecentAsk found for one PostToolUse fire.
type askScan struct {
	rec  decisionRecord // the ask the outcome joins; zero when join is ""
	join string         // "edit", "window", or "" when nothing joined
	// passed is set, with unjoined true, only when nothing joined and an ask was
	// passed over for its fingerprint and not yet accounted for (#464).
	passed   decisionRecord
	unjoined bool
}

// recentUnrecordedAsk reports only the join half of scanRecentAsk: the ask an
// outcome answers, if any, and by which track.
func recentUnrecordedAsk(path, file, editHash, session string) (rec decisionRecord, join string, found bool) {
	res := scanRecentAsk(path, file, editHash, session)
	return res.rec, res.join, res.join != ""
}

// windowSessionMatch reports whether a logged ASK may be the window track's
// match for an outcome from session. The window track has no fingerprint to
// tell edits apart, so without this a second session's unrelated edit to the
// same file was recorded as the approval of the first session's ask — inflating
// fpreport and training learned-allow on an approval nobody gave (#459).
//
// An ask with no session, or an outcome with none, matches: every ask written
// before #458 lacks one, including the pre-#300 asks with no Edit that the
// window track exists for, so treating "" as a mismatch would drop their
// approvals. The price is that the filter does nothing for those records.
func windowSessionMatch(recSession, session string) bool {
	return recSession == "" || session == "" || recSession == session
}
