package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: no cgo, builds anywhere Go does

	"ritam/internal/ports"
)

// SQLite is the persistent store: one file holding every task, message,
// event, decision, disagreement, knowledge entry and artifact, so a task --
// and its follow-ups -- survive a restart.
//
// It implements exactly the same ports.* interfaces as the in-memory store,
// with the same semantics (the conformance tests run against both).
//
// Messages and events are append-only and fixed in shape, so they get real
// columns: they are what one inspects with the sqlite3 shell. Tasks,
// decisions, disagreements, knowledge and artifacts are stored as a JSON
// document next to the few columns used for lookup, so adding a field to a
// domain type never needs a migration.
type SQLite struct {
	db     *sql.DB
	path   string
	unlock func()
	opts   Options
	// made is the rows the migrations wrote as they made a new database:
	// the full-text index writes rows of its own as it is created.
	// Changes leaves them out, so a database nobody has written to reads
	// as unchanged, as it did before there was an index.
	made int64
}

// Options adjusts how a database is opened.
type Options struct {
	// BeforeUpgrade runs when an existing database is about to be brought
	// to a newer schema, with the database open and nothing changed yet:
	// the moment to take a backup. An error stops the upgrade.
	BeforeUpgrade func(s *SQLite, from, to int) error
}

// OpenSQLite opens (creating if needed) the database at path and brings its
// schema up to date.
func OpenSQLite(path string) (*SQLite, error) {
	return OpenSQLiteWith(path, Options{})
}

// OpenSQLiteWith is OpenSQLite with options.
func OpenSQLiteWith(path string, opts Options) (*SQLite, error) {
	if path == "" {
		return nil, errors.New("sqlite: empty database path")
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("sqlite: create %s: %w", dir, err)
		}
	}
	unlock, err := lockDatabase(path)
	if err != nil {
		return nil, err
	}
	// The pragmas ride on the DSN so every connection the pool opens gets
	// them, not just the first.
	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(1)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", fileURI(path)+"?"+q.Encode())
	if err != nil {
		unlock()
		return nil, fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	// One connection serialises every statement. The orchestrator's writes
	// are tiny and infrequent next to an agent turn, and a single writer
	// can never hit SQLITE_BUSY against itself.
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)
	// The lock is on path, so a database opened anywhere else would be
	// shared with another project under two different locks.
	if err := checkMainFile(db, path); err != nil {
		_ = db.Close()
		unlock()
		return nil, err
	}

	s := &SQLite{db: db, path: path, unlock: unlock, opts: opts}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		unlock()
		return nil, err
	}
	return s, nil
}

// fileURI is path as a file: URI that SQLite reads back as exactly path.
// The driver parses the DSN as a URI, where '#' starts a fragment, '?' the
// query and '%' an escape: a project folder called C#App would otherwise
// open a database called C, shared with every C#-something project beside
// it. The replacer makes a single pass, so the '%' an escape adds is never
// escaped again. A UNC path (\\server\share\...) is given an empty
// authority: as file://server/share/... SQLite refused the server ("invalid
// uri authority"), or dropped it when it was localhost, so a project on a
// network share never opened.
func fileURI(path string) string {
	p := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
	if strings.HasPrefix(p, "//") {
		return "file://" + p
	}
	return "file:" + p
}

// checkMainFile makes sure the main database db opened is the file at path,
// so a path SQLite reads differently from the OS is refused rather than
// opening another file. It compares with os.SameFile, not the strings: on
// macOS /var is a link to /private/var, and Windows paths differ in case
// and in 8.3 short names.
func checkMainFile(db *sql.DB, path string) error {
	var file string
	if err := db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return fmt.Errorf("sqlite: open %s: %w", path, err)
	}
	opened, err := os.Stat(file)
	if err != nil {
		return fmt.Errorf("sqlite: opened %s instead of %s: %w", file, path, err)
	}
	want, err := os.Stat(path)
	if err != nil || !os.SameFile(opened, want) {
		return fmt.Errorf("sqlite: opened %s instead of %s", file, path)
	}
	return nil
}

// Snapshot writes a consistent copy of the database to path, which must not
// exist yet. Unlike copying the file, it includes changes still in the
// write-ahead log, and it is safe while the database is in use.
func (s *SQLite) Snapshot(ctx context.Context, path string) error {
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		return fmt.Errorf("sqlite: snapshot %s: %w", s.path, err)
	}
	return nil
}

// Changes counts the rows changed through this database handle since it was
// opened, leaving out those the migrations wrote making a new database.
// Two equal readings mean nothing was written in between.
func (s *SQLite) Changes(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT total_changes()").Scan(&n)
	return n - s.made, err
}

// Storage returns the repositories backed by this database.
func (s *SQLite) Storage() *ports.Storage {
	return storageOn(s.db, &sqliteTransactor{db: s.db})
}

// Path is the database file.
func (s *SQLite) Path() string { return s.path }

// Close checkpoints the write-ahead log and closes the database.
func (s *SQLite) Close() error {
	release, err := s.CloseKeepingLock()
	release()
	return err
}

// CloseKeepingLock closes the database but keeps this process's lock on
// it, for a caller that replaces the file (restore) and must keep other
// ritam instances out until it is done. release drops the lock.
func (s *SQLite) CloseKeepingLock() (release func(), err error) {
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	err = s.db.Close()
	release = func() {}
	if s.unlock != nil {
		release, s.unlock = s.unlock, nil
	}
	return release, err
}

// CheckFile reports whether path holds a database this build can open:
// SQLite's quick_check passes and the schema version is 1 to
// len(migrations). It opens the file read-only and immutable, so it takes
// no lock and leaves no -wal or -shm beside it. An empty file passes the
// quick check at version 0, which is why the version is checked.
func CheckFile(path string) error {
	db, err := sql.Open("sqlite", fileURI(path)+"?mode=ro&immutable=1")
	if err != nil {
		return fmt.Errorf("sqlite: check %s: %w", path, err)
	}
	defer db.Close()
	var result string
	if err := db.QueryRow("PRAGMA quick_check").Scan(&result); err != nil {
		return fmt.Errorf("sqlite: check %s: %w", path, err)
	}
	if result != "ok" {
		return fmt.Errorf("sqlite: check %s: %s", path, result)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("sqlite: check %s: %w", path, err)
	}
	if version < 1 || version > len(migrations) {
		return fmt.Errorf("sqlite: %s is at schema version %d; this build opens 1 to %d", path, version, len(migrations))
	}
	return nil
}

// migrations are applied in order; PRAGMA user_version records how many have
// run. Never edit a released migration: append a new one.
var migrations = []string{
	// 1: initial schema.
	`
	CREATE TABLE sequences (
		name TEXT PRIMARY KEY,
		n    INTEGER NOT NULL
	);

	CREATE TABLE tasks (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- creation order
		id         TEXT NOT NULL UNIQUE,
		state      TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		data       TEXT NOT NULL                      -- JSON domain.Task
	);

	CREATE TABLE messages (
		seq               INTEGER PRIMARY KEY AUTOINCREMENT,
		id                TEXT NOT NULL UNIQUE,
		task_id           TEXT NOT NULL,
		from_agent        TEXT NOT NULL,
		to_agent          TEXT NOT NULL,
		type              TEXT NOT NULL,
		content           TEXT NOT NULL,
		timestamp         TEXT NOT NULL,
		requires_response INTEGER NOT NULL,
		in_reply_to       TEXT NOT NULL,
		round             INTEGER NOT NULL,
		metadata          TEXT NOT NULL               -- JSON object, or ''
	);
	CREATE INDEX messages_task ON messages(task_id, seq);

	CREATE TABLE events (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT,
		id         TEXT NOT NULL,
		type       TEXT NOT NULL,
		task_id    TEXT NOT NULL,
		agent_id   TEXT NOT NULL,
		message_id TEXT NOT NULL,
		timestamp  TEXT NOT NULL,
		summary    TEXT NOT NULL,
		details    TEXT NOT NULL                      -- JSON object, or ''
	);
	CREATE INDEX events_task ON events(task_id, seq);

	CREATE TABLE decisions (
		seq     INTEGER PRIMARY KEY AUTOINCREMENT,
		id      TEXT NOT NULL UNIQUE,
		task_id TEXT NOT NULL,
		status  TEXT NOT NULL,
		data    TEXT NOT NULL
	);
	CREATE INDEX decisions_task ON decisions(task_id, seq);

	CREATE TABLE disagreements (
		seq      INTEGER PRIMARY KEY AUTOINCREMENT,
		id       TEXT NOT NULL UNIQUE,
		task_id  TEXT NOT NULL,
		resolved INTEGER NOT NULL,
		data     TEXT NOT NULL
	);
	CREATE INDEX disagreements_task ON disagreements(task_id, seq);

	CREATE TABLE knowledge (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT,
		id         TEXT NOT NULL UNIQUE,
		task_id    TEXT NOT NULL,
		agent_id   TEXT NOT NULL,
		category   TEXT NOT NULL,
		data       TEXT NOT NULL
	);
	CREATE INDEX knowledge_task ON knowledge(task_id);

	CREATE TABLE artifacts (
		seq     INTEGER PRIMARY KEY AUTOINCREMENT,
		id      TEXT NOT NULL UNIQUE,
		task_id TEXT NOT NULL,
		data    TEXT NOT NULL
	);
	CREATE INDEX artifacts_task ON artifacts(task_id, seq);
	`,

	// 2: a revision number on each task, so an update written from a copy
	// read before someone else's change is refused rather than undoing it.
	// Existing tasks start at revision 1, like new ones.
	`
	ALTER TABLE tasks ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
	`,

	// 3: each stored message's way to each recipient. Inboxes lived only in
	// memory, and a pause, a crash or a restart dropped what was waiting in
	// them.
	`
	CREATE TABLE deliveries (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- queue order
		message_id TEXT NOT NULL,
		recipient  TEXT NOT NULL,
		task_id    TEXT NOT NULL,
		status     TEXT NOT NULL,                     -- queued, sent, acknowledged
		turn_id    TEXT NOT NULL,                     -- the turn that last carried it, or ''
		queued_at  TEXT NOT NULL,
		sent_at    TEXT NOT NULL,                     -- '' until sent
		UNIQUE (message_id, recipient)
	);
	CREATE INDEX deliveries_task ON deliveries(task_id, seq);
	CREATE INDEX deliveries_turn ON deliveries(turn_id);
	`,

	// 4: every agent turn: what it was handed, how it ended and what it
	// cost. Nothing recorded which messages went into which turn.
	`
	CREATE TABLE turns (
		seq               INTEGER PRIMARY KEY AUTOINCREMENT, -- start order
		id                TEXT NOT NULL UNIQUE,
		task_id           TEXT NOT NULL,
		agent_id          TEXT NOT NULL,
		messages          TEXT NOT NULL,                     -- JSON array of message ids
		started_at        TEXT NOT NULL,
		ended_at          TEXT NOT NULL,                     -- '' while running
		outcome           TEXT NOT NULL,                     -- '', completed, failed, killed
		failure_kind      TEXT NOT NULL,
		cost_usd          REAL NOT NULL,
		input_tokens      INTEGER NOT NULL,
		output_tokens     INTEGER NOT NULL,
		cache_read_tokens INTEGER NOT NULL
	);
	CREATE INDEX turns_task ON turns(task_id, seq);
	`,

	// 5: what each write-enabled turn changed in the workspace, so a change
	// can be reviewed, verified and reverted on its own, and on each turn
	// the change set it made.
	`
	CREATE TABLE changesets (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- creation order
		id         TEXT NOT NULL UNIQUE,
		task_id    TEXT NOT NULL,
		agent_id   TEXT NOT NULL,                     -- '' = external
		turn_id    TEXT NOT NULL,
		state      TEXT NOT NULL,
		hash       TEXT NOT NULL,
		version    INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		data       TEXT NOT NULL                      -- JSON domain.ChangeSet
	);
	CREATE INDEX changesets_task ON changesets(task_id, seq);
	ALTER TABLE turns ADD COLUMN change_set TEXT NOT NULL DEFAULT '';
	`,

	// 6: what each turn's prompt was made of and how full the session was,
	// so the prompt and delivery optimisations can be measured. The prompt's
	// mode (new, resumed or rebuilt session) is kept because the measures
	// that matter are per resumed turn.
	`
	ALTER TABLE turns ADD COLUMN cache_write_tokens INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE turns ADD COLUMN prompt_mode        TEXT    NOT NULL DEFAULT '';
	ALTER TABLE turns ADD COLUMN prompt_bytes       INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE turns ADD COLUMN prompt_system      INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE turns ADD COLUMN prompt_sections    TEXT    NOT NULL DEFAULT '{}';
	ALTER TABLE turns ADD COLUMN brief_version      TEXT    NOT NULL DEFAULT '';
	ALTER TABLE turns ADD COLUMN context_tokens     INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE turns ADD COLUMN context_window     INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE turns ADD COLUMN wake               INTEGER NOT NULL DEFAULT 1;  -- 0 = started only for passive deliveries
	ALTER TABLE turns ADD COLUMN reply_kind         TEXT    NOT NULL DEFAULT ''; -- message, no_reply, malformed, failed
	`,

	// 7: a short id for each message, numbered per task (M12), which agents
	// can cite in a few tokens, and the messages a message refers to (a
	// JSON array of ids). Messages recorded before keep no short id.
	`
	ALTER TABLE messages ADD COLUMN short_id TEXT NOT NULL DEFAULT '';
	ALTER TABLE messages ADD COLUMN refs     TEXT NOT NULL DEFAULT '';
	CREATE INDEX messages_short ON messages(task_id, short_id);
	`,

	// 8: whether a delivery should start its recipient's turn or wait for
	// the next one. Every delivery woke its recipient before, so those
	// already queued keep waking it.
	`
	ALTER TABLE deliveries ADD COLUMN mode TEXT NOT NULL DEFAULT 'wake'; -- wake, passive
	`,

	// 9: each run of a configured verification command, tied to the exact
	// change it verified: a gate passes on a run only while the hash it
	// verified is still the change set's (or the workspace's) current one.
	`
	CREATE TABLE verification_runs (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- creation order
		id         TEXT NOT NULL UNIQUE,              -- VR-012
		task_id    TEXT NOT NULL,
		change_set TEXT NOT NULL,                     -- '' = the workspace as it stands
		hash       TEXT NOT NULL,
		name       TEXT NOT NULL,
		status     TEXT NOT NULL,
		started_at TEXT NOT NULL,
		ended_at   TEXT NOT NULL,                     -- '' while it runs
		data       TEXT NOT NULL                      -- JSON domain.VerificationRun
	);
	CREATE INDEX verification_runs_task ON verification_runs(task_id, seq);
	`,

	// 10: each write-enabled agent's private working copy of the workspace
	// per task (a lane): where it is, its baseline and its state, so a lane
	// is found again after a restart and removed once its task is long over.
	`
	CREATE TABLE lanes (
		seq      INTEGER PRIMARY KEY AUTOINCREMENT, -- creation order
		task_id  TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		state    TEXT NOT NULL,
		version  INTEGER NOT NULL DEFAULT 1,
		data     TEXT NOT NULL,                     -- JSON domain.Lane
		UNIQUE (task_id, agent_id)
	);
	`,

	// 11: each verdict on a change set, bound to the exact change it judged,
	// so an approval does not carry over to content changed after it. A
	// review counts only while the change set's hash is still the one in it
	// and it is not stale.
	`
	CREATE TABLE change_reviews (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT, -- creation order
		task_id    TEXT NOT NULL,
		change_set TEXT NOT NULL,
		reviewer   TEXT NOT NULL,                     -- an agent, or human
		message_id TEXT NOT NULL UNIQUE,              -- the REVIEW, or the human's own id
		data       TEXT NOT NULL                      -- JSON domain.ChangeReview
	);
	CREATE INDEX change_reviews_cs ON change_reviews(change_set, seq);
	CREATE INDEX change_reviews_task ON change_reviews(task_id, seq);
	`,

	// 12: a full-text index over the knowledge entries' titles and bodies,
	// so the knowledge sent with a delivery is ranked by relevance (bm25)
	// rather than found by a substring. Each row's rowid is its entry's
	// seq. The entries already stored are indexed here, and triggers keep
	// the index in step with every write in the statement that makes it,
	// so a rolled-back write leaves no row behind and the index can never
	// disagree with the entries after a commit. The JSON keys are the Go
	// field names: domain.KnowledgeEntry has no JSON tags.
	`
	CREATE VIRTUAL TABLE knowledge_fts USING fts5(
		entry_id UNINDEXED, task_id UNINDEXED, category UNINDEXED,
		title, body, tokenize = 'porter unicode61');
	INSERT INTO knowledge_fts(rowid, entry_id, task_id, category, title, body)
		SELECT seq, id, task_id, category, json_extract(data, '$.Title'), json_extract(data, '$.Body')
		FROM knowledge;
	CREATE TRIGGER knowledge_fts_insert AFTER INSERT ON knowledge BEGIN
		INSERT INTO knowledge_fts(rowid, entry_id, task_id, category, title, body)
		VALUES (new.seq, new.id, new.task_id, new.category,
			json_extract(new.data, '$.Title'), json_extract(new.data, '$.Body'));
	END;
	CREATE TRIGGER knowledge_fts_update AFTER UPDATE ON knowledge BEGIN
		DELETE FROM knowledge_fts WHERE rowid = old.seq;
		INSERT INTO knowledge_fts(rowid, entry_id, task_id, category, title, body)
		VALUES (new.seq, new.id, new.task_id, new.category,
			json_extract(new.data, '$.Title'), json_extract(new.data, '$.Body'));
	END;
	CREATE TRIGGER knowledge_fts_delete AFTER DELETE ON knowledge BEGIN
		DELETE FROM knowledge_fts WHERE rowid = old.seq;
	END;
	`,
}

func (s *SQLite) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("sqlite: read schema version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("sqlite: %s has schema version %d, newer than this build understands (%d); upgrade ritam",
			s.path, version, len(migrations))
	}
	if version > 0 && version < len(migrations) && s.opts.BeforeUpgrade != nil {
		if err := s.opts.BeforeUpgrade(s, version, len(migrations)); err != nil {
			return fmt.Errorf("sqlite: before upgrading %s: %w", s.path, err)
		}
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("sqlite: migration %d: %w", i+1, err)
		}
		// PRAGMA takes no bound parameters.
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("sqlite: migration %d: %w", i+1, err)
		}
	}
	if version == 0 {
		made, err := s.Changes(ctx)
		if err != nil {
			return fmt.Errorf("sqlite: read changes: %w", err)
		}
		s.made = made
	}
	return nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// isUnique reports a UNIQUE / PRIMARY KEY violation.
func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// insert runs an INSERT, mapping a duplicate id to ports.ErrAlreadyExists.
func insert(ctx context.Context, db dbtx, what, id, query string, args ...any) error {
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		if isUnique(err) {
			return fmt.Errorf("%w: %s %s", ports.ErrAlreadyExists, what, id)
		}
		return fmt.Errorf("sqlite: insert %s %s: %w", what, id, err)
	}
	return nil
}

// update runs an UPDATE, mapping "no such row" to ports.ErrNotFound.
func update(ctx context.Context, db dbtx, what, id, query string, args ...any) error {
	res, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("sqlite: update %s %s: %w", what, id, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: %s %s", ports.ErrNotFound, what, id)
	}
	return nil
}

// getJSON loads one JSON document.
func getJSON[T any](ctx context.Context, db dbtx, what, id, query string, args ...any) (*T, error) {
	var data string
	if err := db.QueryRowContext(ctx, query, args...).Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: %s %s", ports.ErrNotFound, what, id)
		}
		return nil, fmt.Errorf("sqlite: get %s %s: %w", what, id, err)
	}
	v := new(T)
	if err := json.Unmarshal([]byte(data), v); err != nil {
		return nil, fmt.Errorf("sqlite: decode %s %s: %w", what, id, err)
	}
	return v, nil
}

// listJSON loads every JSON document a query returns, in its order.
func listJSON[T any](ctx context.Context, db dbtx, what, query string, args ...any) ([]*T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite: list %s: %w", what, err)
	}
	defer rows.Close()
	out := []*T{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		v := new(T)
		if err := json.Unmarshal([]byte(data), v); err != nil {
			return nil, fmt.Errorf("sqlite: decode %s: %w", what, err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func encode(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// encodeMap stores an empty or nil map as ” so absent stays absent.
func encodeMap(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decodeMap(s string) (map[string]string, error) {
	if s == "" {
		return nil, nil
	}
	var m map[string]string
	err := json.Unmarshal([]byte(s), &m)
	return m, err
}

// formatTime keeps the offset, so a time read back shows the same wall clock
// (time.Parse returns Local when the offset is the local one).
func formatTime(t time.Time) string { return t.Format(time.RFC3339Nano) }

func parseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
