package snapshot

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inth3shadows/runecho/internal/dirstate"
	"github.com/inth3shadows/runecho/internal/gitutil"
)

// Repo is an enrolled repository — the stable identity the oracle scopes all
// snapshot history by. The repos table is the single registry (no external
// manifest), foreign-keyed to snapshots so identity and history share one
// integrity boundary.
type Repo struct {
	ID          int64
	Name        string
	Path        string // enrollment lookup key (UNIQUE); never changes after enroll
	SourceRoot  string // directory walked for IR generation (schema V3; = Path for most repos)
	CommonDir   string // git-common-dir; stable lookup key across worktrees (schema V4; may be empty for pre-V4 rows)
	FileCap     int    // 0 = unlimited; honest-coverage cap for huge repos
	EnrolledAt  time.Time
	LastIndexed time.Time // zero if never indexed
	ParseErrors int
	// SupportedSeen is how many supported-extension files the last (re)index walk
	// encountered, including beyond the cap (schema V5; 0 = not yet measured).
	// Against the latest snapshot's file count it yields coverage %.
	SupportedSeen int
}

// EffectiveSourceRoot returns the directory to walk for IR generation. For repos
// enrolled before schema V3 where source_root may be empty, falls back to Path.
func (r *Repo) EffectiveSourceRoot() string {
	if r.SourceRoot != "" {
		return r.SourceRoot
	}
	return r.Path
}

// EnrollRepo registers a repo and returns its id. Strict: returns an error if the
// name or path is already taken (callers wanting auto-disambiguation handle that
// at their layer). sourceRoot is the directory walked for IR generation; when
// empty it defaults to path (the typical case for non-bare-repo layouts).
func (db *DB) EnrollRepo(name, path, sourceRoot string, fileCap int) (int64, error) {
	if sourceRoot == "" {
		sourceRoot = path
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	res, err := db.conn.Exec(
		`INSERT INTO repos (name, path, source_root, file_cap, enrolled_at) VALUES (?, ?, ?, ?, ?)`,
		name, path, sourceRoot, fileCap, ts,
	)
	if err != nil {
		return 0, fmt.Errorf("enroll repo %q: %w", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// GetRepoByPath returns the repo enrolled at path, or nil, nil if none.
func (db *DB) GetRepoByPath(path string) (*Repo, error) {
	return scanRepo(db.conn.QueryRow(
		`SELECT id, name, path, source_root, common_dir, file_cap, enrolled_at, last_indexed, parse_errors, supported_seen
		 FROM repos WHERE path = ?`, path))
}

// GetRepoByName returns the repo with the given name, or nil, nil if none.
func (db *DB) GetRepoByName(name string) (*Repo, error) {
	return scanRepo(db.conn.QueryRow(
		`SELECT id, name, path, source_root, common_dir, file_cap, enrolled_at, last_indexed, parse_errors, supported_seen
		 FROM repos WHERE name = ?`, name))
}

// GetRepoByCommonDir returns the repo whose git-common-dir matches, or nil, nil
// if none. commonDir is the stable identity shared by all worktrees of a repo
// (schema V4); callers must pass a non-empty, normalized (absolute + cleaned)
// value — an empty arg must never match a pre-V4 row whose common_dir is NULL.
func (db *DB) GetRepoByCommonDir(commonDir string) (*Repo, error) {
	if commonDir == "" {
		return nil, nil
	}
	return scanRepo(db.conn.QueryRow(
		`SELECT id, name, path, source_root, common_dir, file_cap, enrolled_at, last_indexed, parse_errors, supported_seen
		 FROM repos WHERE common_dir = ?`, commonDir))
}

// GetReposByCommonDir returns all repos sharing the given git-common-dir, ordered
// by id. Usually a single row, but a bare repo whose worktrees are each
// independently enrolled yields several — ResolveRepo disambiguates those by the
// current worktree's path (issue #61). Empty commonDir matches nothing (a pre-V4
// NULL row must never match).
func (db *DB) GetReposByCommonDir(commonDir string) ([]*Repo, error) {
	if commonDir == "" {
		return nil, nil
	}
	rows, err := db.conn.Query(
		`SELECT id, name, path, source_root, common_dir, file_cap, enrolled_at, last_indexed, parse_errors, supported_seen
		 FROM repos WHERE common_dir = ? ORDER BY id`, commonDir)
	if err != nil {
		return nil, fmt.Errorf("repos by common_dir: %w", err)
	}
	defer rows.Close()

	var out []*Repo
	for rows.Next() {
		r, err := scanRepoRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetRepoCommonDir records a repo's git-common-dir (schema V4). Used both at
// enroll time and as a lazy backfill the first time the guard resolves a pre-V4
// repo via the worktree-list shim, after which lookup keys on common_dir in O(1).
func (db *DB) SetRepoCommonDir(id int64, commonDir string) error {
	if _, err := db.conn.Exec(
		`UPDATE repos SET common_dir = ? WHERE id = ?`, commonDir, id); err != nil {
		return fmt.Errorf("set common_dir for repo %d: %w", id, err)
	}
	return nil
}

// ListRepos returns all enrolled repos, ordered by name.
func (db *DB) ListRepos() ([]Repo, error) {
	rows, err := db.conn.Query(
		`SELECT id, name, path, source_root, common_dir, file_cap, enrolled_at, last_indexed, parse_errors, supported_seen
		 FROM repos ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	defer rows.Close()

	var repos []Repo
	for rows.Next() {
		r, err := scanRepoRows(rows)
		if err != nil {
			return nil, err
		}
		repos = append(repos, *r)
	}
	return repos, rows.Err()
}

// RemoveRepo deletes a repo by id. Returns an error if the repo has any
// snapshots — use PurgeRepo to remove the repo and its full history atomically.
// Count and delete run in one transaction so a snapshot inserted between them
// can't be orphaned by the repo-row delete.
func (db *DB) RemoveRepo(id int64) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("begin remove: %w", err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM snapshots WHERE repo_id = ?`, id).Scan(&n); err != nil {
		return fmt.Errorf("count snapshots before remove: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("repo %d has %d snapshot(s); use PurgeRepo to delete them along with the repo", id, n)
	}
	// The same foreign-key gap PurgeRepo just closed. A repo with zero snapshots
	// but an activated contract reaches the DELETE below and fails
	// SQLITE_CONSTRAINT_FOREIGNKEY exactly as PurgeRepo did — the snapshot count
	// above says nothing about contracts. Latent (only tests call this today),
	// which is why it survived the fix to its sibling; the fence test now covers
	// both entry points so it cannot come back through this one.
	if _, err := tx.Exec(`DELETE FROM contracts WHERE repo_id = ?`, id); err != nil {
		return fmt.Errorf("remove repo %d: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM repos WHERE id = ?`, id); err != nil {
		return fmt.Errorf("remove repo %d: %w", id, err)
	}
	return tx.Commit()
}

// deleteSnapshotsTx deletes every snapshot matching snapshotWhere along with its
// files, and then every contents row that no file uses any more.
//
// This is the ONLY place the child-to-parent deletion order lives. It exists
// because the schema deliberately has no ON DELETE CASCADE (issue #13): adding
// one requires a table-rebuild migration, and SQLite ignores
// `PRAGMA foreign_keys=OFF` inside a transaction — which every migration here
// runs in — so the rebuild's DROP TABLE would fire the very cascade it was
// adding and silently empty the child tables mid-migration, then commit clean.
// Trading a silent, unrecoverable data-loss risk on real stores for a
// constraint that only guards against a future caller is the wrong side of that
// bet — and the constraint buys less than it looks like. `PRAGMA
// foreign_keys=ON` is set at Open, and with no ON DELETE action SQLite does not
// silently orphan rows: it REFUSES the delete. A path that forgets its children
// fails loudly and rolls back. So integrity is already guaranteed; CASCADE would
// only be the convenience of deleting children instead of erroring.
// (Pinned by TestForgettingChildrenFailsLoudlyRatherThanOrphaning — if that
// pragma ever goes away, that test fails and this reasoning must be revisited.)
//
// Contents (V10) are different, because files point at them and not the other
// way round. Deleting one still in use is refused as above. Forgetting to delete
// one is not: it stays as wasted space, which VerifyContents reports. That is
// the other reason for a single delete path.
//
// Funnelling both delete paths through one helper is the cheaper mitigation for
// the risk CASCADE would have covered — there is no ordering left for a third
// caller to get wrong. Re-open #13 if a delete path ever appears outside this
// helper, or if the store stops being rebuildable by reindexing.
//
// snapshotWhere is a code-controlled SQL fragment over `snapshots` aliased `s`,
// never user input; its placeholders are filled from args on every statement.
func deleteSnapshotsTx(tx *sql.Tx, snapshotWhere string, args ...any) error {
	// A temp table, because the list outlives the files it is read from and can
	// be longer than a statement's bound parameters.
	if err := execAll(tx, []string{
		`CREATE TEMP TABLE IF NOT EXISTS unused_contents (id INTEGER PRIMARY KEY)`,
		`DELETE FROM temp.unused_contents`,
	}); err != nil {
		return err
	}
	stmts := []string{
		`INSERT OR IGNORE INTO temp.unused_contents
			SELECT f.content_id FROM files f JOIN snapshots s ON f.snapshot_id = s.id WHERE ` + snapshotWhere,
		`DELETE FROM files WHERE snapshot_id IN (
			SELECT s.id FROM snapshots s WHERE ` + snapshotWhere + `)`,
		`DELETE FROM snapshots WHERE id IN (
			SELECT s.id FROM snapshots s WHERE ` + snapshotWhere + `)`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q, args...); err != nil {
			return err
		}
	}
	return deleteUnusedContentsTx(tx)
}

// PurgeRepo deletes a repo and its entire snapshot history (files, snapshots,
// contents nothing else uses, contracts, then the repo row) in one transaction — no orphaned
// rows.
//
// contracts.repo_id REFERENCES repos(id) with no ON DELETE action (see
// migrateV9's doc comment for why: no CASCADE, because a rebuild migration in
// this codebase is a data-loss trap — #13/PR #196). Without an explicit delete
// here, DELETE FROM repos fails its foreign-key check for any repo that ever
// had a contract activated, the whole transaction rolls back, and the repo is
// left permanently unpurgeable — this is what made issue #370's stuck row
// survive `repo prune-missing --yes`. That row is enrollment id=430; the
// `(787)` in the issue's pasted error is SQLITE_CONSTRAINT_FOREIGNKEY
// (19 | 3<<8), the extended error code for the class of failure, not a row id.
// The issue misreads it and orphans_test.go says so; stated here too because
// this is where the next reader looks.
func (db *DB) PurgeRepo(id int64) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("begin purge: %w", err)
	}
	defer tx.Rollback()
	if err := deleteSnapshotsTx(tx, `s.repo_id = ?`, id); err != nil {
		return fmt.Errorf("purge repo %d: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM contracts WHERE repo_id = ?`, id); err != nil {
		return fmt.Errorf("purge repo %d: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM repos WHERE id = ?`, id); err != nil {
		return fmt.Errorf("purge repo %d: %w", id, err)
	}
	return tx.Commit()
}

// DeleteAutoSnapshots removes the repo's rolling auto-fresh snapshots (label
// "auto") and their child rows. The PostToolUse auto-fresh hook (E6) calls this
// before writing a new "auto" snapshot, so at most one exists per repo at a time:
// the guard always reads the latest snapshot's symbols, but history is never
// bloated by a snapshot-per-edit, and manual snapshots (reindex/session-start/…)
// are never touched.
func (db *DB) DeleteAutoSnapshots(repoID int64) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return fmt.Errorf("begin delete auto snapshots: %w", err)
	}
	defer tx.Rollback()
	if err := deleteAutoSnapshotsTx(tx, repoID); err != nil {
		return err
	}
	return tx.Commit()
}

// deleteAutoSnapshotsTx removes the repo's "auto" snapshots and their child rows
// using the provided transaction. The deletion order lives in deleteSnapshotsTx,
// not here — see its comment for why the schema carries no ON DELETE CASCADE.
func deleteAutoSnapshotsTx(tx *sql.Tx, repoID int64) error {
	if err := deleteSnapshotsTx(tx, `s.repo_id = ? AND s.label = 'auto'`, repoID); err != nil {
		return fmt.Errorf("delete auto snapshots for repo %d: %w", repoID, err)
	}
	return nil
}

// pruneReindexWhere builds the snapshotWhere fragment matching every "reindex"
// snapshot beyond the newest keepN for its repo — i.e. one with at least keepN
// newer reindex siblings in the same repo. repoID == 0 spans every repo.
//
// Both the dry-run count and the delete are built from THIS function, so
// "what prune would remove" and "what prune removes" cannot drift apart. That
// matters more than it looks: a preview that diverges from the action is worse
// than no preview, because it is trusted.
//
// Only "reindex" is ever a candidate. It is the sole high-volume label (4,878
// of 5,098 rows on the store that motivated #351); "auto" is already capped at
// one row per repo by RollAutoSnapshot; and session-start / probe / manual
// labels are exactly the deliberate reference points `diff --since=<label>`
// and truth-trail pin, so pruning them would break a real feature to reclaim
// roughly nothing.
//
// The correlated COUNT(*) mirrors the subquery style already used in
// GetLatestByLabel rather than reaching for ROW_NUMBER(), which keeps this
// clear of any question about the vendored SQLite build's window-function
// support. At this table's size the difference is unmeasurable; revisit if a
// store ever reaches hundreds of thousands of snapshots.
func pruneReindexWhere(repoID int64, keepN int) (string, []any) {
	where := `s.label = '` + ReindexLabel + `' AND (
		SELECT COUNT(*) FROM snapshots s2
		WHERE s2.repo_id = s.repo_id AND s2.label = s.label
		  AND (s2.timestamp > s.timestamp OR (s2.timestamp = s.timestamp AND s2.id > s.id))
	) >= ?`
	args := []any{keepN}
	if repoID != 0 {
		where = `s.repo_id = ? AND ` + where
		args = append([]any{repoID}, args...)
	}
	return where, args
}

// pruneChunkSize bounds how many snapshots one prune transaction deletes, and
// therefore how long it can hold the store's write lock. Sized against the 5s
// busy_timeout in setPragmas with room to spare: the worst repo measured on a
// real store deleted 885 snapshots in 27s (~30ms each), so 50 puts a chunk
// around 1.5s even on that repo's unusually heavy snapshots.
//
// Larger would be marginally faster overall and would reintroduce the lock
// starvation this exists to prevent; much smaller pays a commit per handful of
// rows for no benefit.
const pruneChunkSize = 50

// CountPruneReindexCandidates reports how many snapshots
// PruneReindexSnapshots(repoID, keepN) would delete, without deleting anything.
// Powers `repo prune --dry-run`.
func (db *DB) CountPruneReindexCandidates(repoID int64, keepN int) (int64, error) {
	if keepN < 1 {
		return 0, fmt.Errorf("keepN must be >= 1, got %d", keepN)
	}
	where, args := pruneReindexWhere(repoID, keepN)
	var n int64
	if err := db.conn.QueryRow(`SELECT COUNT(*) FROM snapshots s WHERE `+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count prune candidates: %w", err)
	}
	return n, nil
}

// PruneReindexSnapshots deletes "reindex" snapshots beyond the newest keepN per
// repo (every repo when repoID == 0), and returns how many it removed.
//
// The deletion goes through deleteSnapshotsTx — the one delete path
// (issue #13). Do not add a second one here or anywhere else; see that
// function's comment for why the schema carries no ON DELETE CASCADE and why
// funnelling every delete through it is the mitigation that replaces one.
//
// The delete is CHUNKED — many short transactions, not one long one. Measured
// on a real 1.3GB store, a single-transaction prune held the write lock for 63
// seconds while deleting 2.9M symbol rows, against the 5s busy_timeout
// setPragmas sets. That is tolerable for a one-off manual command and not
// tolerable now that `reindex --all --prune` runs hourly: a concurrent
// PostToolUse RollAutoSnapshot or post-commit reindex blocks for 5s, fails
// "database is locked", and the guard's freshness silently degrades for the
// whole window.
//
// Two measurements shaped this. The cost is NOT the correlated subquery —
// counting is 0.37s of the 63s, and a covering index on
// (repo_id, label, timestamp) changed the query plan without moving the total.
// It is the child-row deletes. And batching per repo is not a tight enough
// bound either: the largest repo alone held the lock 27s. Only a bound on
// snapshots-per-transaction is independent of how lopsided the store is.
//
// The trade-off this accepts: a store-wide prune is no longer atomic. A failure
// partway leaves earlier chunks deleted. That is the right side of the trade —
// pruned history is redundant by construction (the newest keepN survive and a
// reindex regenerates current state), so partial progress beats rolling back an
// hour of work because the last chunk errored. Callers get the true count of
// what was removed alongside the error.
func (db *DB) PruneReindexSnapshots(repoID int64, keepN int) (int64, error) {
	if keepN < 1 {
		return 0, fmt.Errorf("keepN must be >= 1, got %d", keepN)
	}

	doomed, err := db.prunableSnapshotIDs(repoID, keepN)
	if err != nil {
		return 0, err
	}

	var total int64
	for start := 0; start < len(doomed); start += pruneChunkSize {
		end := min(start+pruneChunkSize, len(doomed))
		n, err := db.deleteSnapshotChunk(doomed[start:end])
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// prunableSnapshotIDs resolves which snapshots the policy condemns, newest
// first, as a plain read. Snapshots arriving between this read and the deletes
// can only ADD to the prunable set, never remove from it (a new snapshot pushes
// older siblings further past keepN), so a stale-but-conservative list is safe:
// the extras are simply caught by the next run.
func (db *DB) prunableSnapshotIDs(repoID int64, keepN int) ([]int64, error) {
	where, args := pruneReindexWhere(repoID, keepN)
	rows, err := db.conn.Query(`SELECT s.id FROM snapshots s WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list prune candidates: %w", err)
	}
	defer rows.Close()

	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan prune candidate: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list prune candidates: %w", err)
	}
	// The pool is capped at one connection, so these rows must be fully drained
	// before any delete transaction can begin. They are, by the loop above.
	return ids, nil
}

// deleteSnapshotChunk removes one bounded batch of snapshots and their child
// rows in a single transaction, through deleteSnapshotsTx. The IN-list is built
// from int64s this package selected — never from user input — which keeps
// deleteSnapshotsTx's "code-controlled fragment" contract intact.
func (db *DB) deleteSnapshotChunk(ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	where := `s.id IN (` + placeholders + `)`
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}

	tx, err := db.conn.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin prune chunk: %w", err)
	}
	defer tx.Rollback()
	if err := deleteSnapshotsTx(tx, where, args...); err != nil {
		return 0, fmt.Errorf("prune reindex snapshots: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit prune chunk: %w", err)
	}
	return int64(len(ids)), nil
}

// TouchRepo records indexing state after a (re)index: when it last ran, how
// many parse errors were seen, and how many supported files the walk
// encountered (self-observing / honest-coverage guarantees).
func (db *DB) TouchRepo(id int64, lastIndexed time.Time, parseErrors, supportedSeen int) error {
	res, err := db.conn.Exec(
		`UPDATE repos SET last_indexed = ?, parse_errors = ?, supported_seen = ? WHERE id = ?`,
		lastIndexed.UTC().Format(time.RFC3339), parseErrors, supportedSeen, id,
	)
	if err != nil {
		return fmt.Errorf("touch repo %d: %w", id, err)
	}
	// A zero-row update means id matched no repo (stale/wrong ID). Surface it
	// rather than reporting success — a silent no-op here hides a caller bug.
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("touch repo %d: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("touch repo %d: no such repo", id)
	}
	return nil
}

func scanRepo(row *sql.Row) (*Repo, error) {
	r, err := scanRepoCols(row.Scan)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return r, err
}

func scanRepoRows(rows *sql.Rows) (*Repo, error) {
	return scanRepoCols(rows.Scan)
}

// scanRepoCols scans the standard repo column order via the given Scan closure,
// shared by *sql.Row and *sql.Rows. last_indexed is nullable; source_root is
// nullable for pre-V3 rows (though migrateV3 backfills it to path for all existing rows).
func scanRepoCols(scan func(...any) error) (*Repo, error) {
	var r Repo
	var sourceRoot sql.NullString
	var commonDir sql.NullString
	var enrolled string
	var lastIndexed sql.NullString
	if err := scan(&r.ID, &r.Name, &r.Path, &sourceRoot, &commonDir, &r.FileCap, &enrolled, &lastIndexed, &r.ParseErrors, &r.SupportedSeen); err != nil {
		return nil, err
	}
	if sourceRoot.Valid {
		r.SourceRoot = sourceRoot.String
	}
	if commonDir.Valid {
		r.CommonDir = commonDir.String
	}
	var parseErr error
	r.EnrolledAt, parseErr = time.Parse(time.RFC3339, enrolled)
	if parseErr != nil {
		fmt.Fprintf(os.Stderr, "runecho: warning: repo %d enrolled_at %q: %v\n", r.ID, enrolled, parseErr)
	}
	if lastIndexed.Valid {
		r.LastIndexed, parseErr = time.Parse(time.RFC3339, lastIndexed.String)
		if parseErr != nil {
			fmt.Fprintf(os.Stderr, "runecho: warning: repo %d last_indexed %q: %v\n", r.ID, lastIndexed.String, parseErr)
			r.LastIndexed = time.Time{}
		}
	}
	return &r, nil
}

// DeriveRepoName builds a default enrollment name from the last two path
// segments (e.g. runecho/master → "runecho-master"), avoiding collisions
// in bare-worktree layouts. Falls back to the basename at a filesystem root.
func DeriveRepoName(root string) string {
	base := filepath.Base(root)
	parent := filepath.Base(filepath.Dir(root))
	if parent == "" || parent == "." || parent == base || parent == string(filepath.Separator) {
		return base
	}
	return parent + "-" + base
}

// UniqueName returns desired if no repo with that name exists in db, otherwise
// returns desired-2, desired-3, … until a free name is found.
func UniqueName(db *DB, desired string) (string, error) {
	name := desired
	for i := 2; ; i++ {
		existing, err := db.GetRepoByName(name)
		if err != nil {
			return "", err
		}
		if existing == nil {
			return name, nil
		}
		name = fmt.Sprintf("%s-%d", desired, i)
	}
}

// Resolution is everything Resolve learned about dir: the enrolled repo when
// one was found, plus the git identities the resolver computed on its way
// there.
//
// The identities are populated where the resolver actually needed them, which
// is not every path. CommonDir is set whenever dir is in a git tree at all
// (tier 1 always asks). TopLevel is only ever asked for when tier 1 does not
// settle the answer, so the O(1) common-dir fast path — the steady state for
// every enrolled repo — returns OK with TopLevel EMPTY. It is guaranteed on the
// miss path, which is the one path a caller reads it on; do not read it as
// "this dir has no working tree" on a hit. Populating it unconditionally would
// buy nothing and cost the fast path a git subprocess, which is the whole point
// of the fast path.
//
// The identities are carried on the MISS path deliberately. Resolving an
// unenrolled tree already runs `rev-parse --git-common-dir`, `rev-parse
// --show-toplevel` and `git worktree list`; before #392 all three results were
// discarded along with the "not enrolled" answer, so the one caller that needs
// to NAME the unenrolled repo (the guard's enrollment notice) would have had to
// spend a fourth subprocess re-deriving data already in hand.
//
// Fault is the other thing the tri-return shape cannot say. ResolveRepo's
// contract folds "transient DB error" into "not enrolled" (see warnResolve
// below), which is correct for fail-open behaviour and wrong for anything that
// PERSISTS a conclusion: a momentarily unreadable history.db on an enrolled
// repo would otherwise be recorded as "this repo is not enrolled" for good.
type Resolution struct {
	Repo      *Repo  // the enrolled repo; nil unless OK
	Root      string // the enrolled path (repo.Path); "" unless OK
	CommonDir string // git-common-dir of dir; "" when dir is not in a git tree
	TopLevel  string // worktree top; always set on a miss, best-effort on a hit (see above)
	Fault     bool   // a real DB error was hit — "not enrolled" is NOT established
	OK        bool   // an enrolled repo was resolved
}

// hit finalizes a Resolution as a successful resolution, keeping the identities
// and the fault bit recorded so far. Value receiver: every warn that could set
// Fault has already run by the time a tier returns.
func (r Resolution) hit(repo *Repo, root string) Resolution {
	r.Repo, r.Root, r.OK = repo, root, true
	return r
}

// ResolveRepo finds the enrolled repo whose git tree contains dir and returns
// it with the enrolled path (repoRoot) and ok=true. Returns ok=false when no
// enrolled repo is reachable from dir (not enrolled, non-git dir, or DB error).
//
// Three-tier resolution mirrors the guard's logic so CLI and guard always agree:
//
//  1. CommonDir fast path — git-common-dir keyed lookup. The common-dir is
//     stable across all worktrees of a repo (bare or not), so a bare-repo
//     claudew worktree resolves in O(1) once common_dir is populated.
//  2. TopLevel tier — git rev-parse --show-toplevel → GetRepoByPath. Handles
//     regular repos enrolled before V4 populated common_dir; backfills on hit.
//  3. Worktree shim — git worktree list → try each registered worktree path.
//     Covers bare-repo layouts where the enrollment used a specific worktree.
//     Also backfills common_dir so the next call takes the fast path.
//
// repoRoot is the enrolled path (repo.Path) in all tiers — callers that need
// a different directory (e.g. the user's actual cwd for live IR generation)
// should ignore repoRoot and use their own path.
func (db *DB) ResolveRepo(dir string) (repo *Repo, repoRoot string, ok bool) {
	r := db.Resolve(dir)
	return r.Repo, r.Root, r.OK
}

// Resolve is ResolveRepo's full answer: the same three tiers, in the same order,
// with the same fail-open posture — see ResolveRepo above for the tier
// documentation, which is not repeated here. It exists so a caller can also read
// the git identities and the DB-fault bit that the tri-return cannot carry.
func (db *DB) Resolve(dir string) Resolution {
	var res Resolution
	// The Get* helpers return (nil, nil) for "not enrolled" (sql.ErrNoRows), so a
	// non-nil error here is ALWAYS a real DB fault. We still degrade to ok=false
	// (callers — guard included — must stay fail-open), but a transient DB error
	// is otherwise indistinguishable from "not enrolled"; warn so the fault is
	// debuggable rather than silent. Matches the package's degraded-state warnings.
	warnResolve := func(tier string, err error) {
		res.Fault = true
		fmt.Fprintf(os.Stderr, "runecho: ResolveRepo %s lookup failed (treating as not-enrolled): %v\n", tier, err)
	}

	// Tier 1: common-dir fast path. A bare repo's worktrees share one common-dir,
	// so several independently-enrolled worktrees can match here (issue #61). When
	// they do, disambiguate to the enrollment whose path is THIS worktree's
	// top-level, so the edit is validated against its own snapshot rather than a
	// sibling worktree's (which may be on different code). A single match keeps the
	// O(1) fast path; the path tie-break only runs in the rare multi-enrollment case.
	commonDir, cdErr := gitutil.CommonDir(dir)
	if cdErr == nil {
		res.CommonDir = commonDir
		repos, err := db.GetReposByCommonDir(commonDir)
		switch {
		case err != nil:
			warnResolve("common-dir", err)
		case len(repos) == 1:
			return res.hit(repos[0], repos[0].Path)
		case len(repos) > 1:
			if top, e := gitutil.TopLevel(dir); e == nil {
				res.TopLevel = top
				for _, r := range repos {
					if filepath.Clean(r.Path) == filepath.Clean(top) {
						return res.hit(r, r.Path)
					}
				}
			}
			// No worktree-specific enrollment matched (e.g. an unenrolled sibling
			// worktree). Fall back to the lowest-id row whose source root still
			// exists on disk, rather than unconditionally repos[0] — in the
			// claudew/codexw workflow the oldest enrollment in a shared
			// common-dir is the one most likely to have been deleted at session
			// end, and since #376 a dead root is a hard block, not a warn-and-pass.
			// Preferring a live sibling over the dead oldest one is a strict
			// improvement: it costs nothing when every candidate is live (the
			// loop below returns immediately), and when every candidate is dead
			// it falls through to the same repos[0] behavior as before (issue
			// #370 — see also PurgeRepo, which is how a dead row actually leaves
			// this table).
			// Tested on r.Path, NOT EffectiveSourceRoot(): r.Path is the value
			// returned as repoRoot, and runecho-guard blocks on exactly that
			// (cmd/runecho-guard/main.go). Judging liveness on a different path
			// than the caller will act on means a `--source-root` enrollment
			// whose worktree is deleted reads as live here and is then refused
			// by the guard, while a fully live sibling was skipped to choose it.
			for _, r := range repos {
				if dirExists(r.Path) {
					return res.hit(r, r.Path)
				}
			}
			return res.hit(repos[0], repos[0].Path)
		}
	}
	// Tier 2: git top-level → exact path lookup. A TopLevel error (dir is a bare
	// repo root or a .git dir — no work tree) must NOT short-circuit the resolver:
	// tier 3 can still recover such a dir via `git worktree list`. So skip tier 2
	// on error and fall through, rather than returning not-enrolled here.
	topLevel, tlErr := gitutil.TopLevel(dir)
	if tlErr == nil {
		res.TopLevel = topLevel
		if r, err := db.GetRepoByPath(topLevel); err != nil {
			warnResolve("top-level", err)
		} else if r != nil {
			db.backfillCommonDir(r.ID, commonDir, cdErr)
			return res.hit(r, topLevel)
		}
	}
	// Tier 3: worktree shim — check all registered worktree paths. Keyed on `dir`,
	// NOT topLevel: `git worktree list` works from a bare root / .git dir (where
	// TopLevel just failed), so a bare-root lookup whose enrollment sits at a
	// linked worktree still resolves. topLevel is "" when tier 2 errored, so the
	// self-skip below is a no-op in that case (nothing to skip) and only elides
	// the already-checked path in the normal case.
	for _, wt := range gitutil.WorktreePaths(dir) {
		if wt == topLevel {
			continue
		}
		if r, err := db.GetRepoByPath(wt); err != nil {
			warnResolve("worktree", err)
		} else if r != nil {
			db.backfillCommonDir(r.ID, commonDir, cdErr)
			return res.hit(r, wt)
		}
	}
	return res
}

// backfillCommonDir records common_dir on a repo resolved via a compat tier so
// the next ResolveRepo call takes the O(1) fast path. Best-effort: errors are
// silently dropped (the compat tier remains as fallback).
func (db *DB) backfillCommonDir(repoID int64, commonDir string, cdErr error) {
	if cdErr == nil && commonDir != "" {
		_ = db.SetRepoCommonDir(repoID, commonDir)
	}
}

// dirExists reports whether p might still be a live directory — the tolerant
// posture, because this is candidate SELECTION: a permission error or a flaky
// mount is not evidence the directory is gone, so it keeps the candidate in
// play. Something that exists but is not a directory is out.
//
// It deliberately does NOT agree with prune-missing's rootIsMissing or the
// guard's own check, and #386 made that disagreement explicit rather than
// removing it — the three postures are named in package dirstate, and each
// caller picks one. The resolver above still tests r.Path (the value its caller
// acts on) rather than trusting any two of them to agree.
func dirExists(p string) bool {
	return dirstate.MayExist(p)
}
