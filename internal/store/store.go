// Package store keeps the sync jobs, their results and logs, the settings,
// and which jobs the daily summaries told about, in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/settings"
	"github.com/rrvieira/syncharr/internal/summary"

	_ "modernc.org/sqlite" // Registers the "sqlite" database/sql driver.
)

// migrations bring the schema up to date: migration i takes a database from
// version i, as recorded in its user_version, to version i+1. Once released,
// a migration must never change: add another one instead.
var migrations = [][]string{
	{
		// A row per sync job. status and reference hold the strings of
		// job.Status and job.Reference. offset_ms is the shift of the
		// subtitles in milliseconds, and log what ffsubsync logged on the
		// last run.
		`CREATE TABLE jobs (
	id          INTEGER PRIMARY KEY,
	subtitles   TEXT NOT NULL,
	video       TEXT NOT NULL,
	status      TEXT NOT NULL,
	created_at  TIMESTAMP NOT NULL,
	started_at  TIMESTAMP,
	finished_at TIMESTAMP,
	attempts    INTEGER NOT NULL DEFAULT 0,
	reference   TEXT NOT NULL DEFAULT '',
	offset_ms   INTEGER NOT NULL DEFAULT 0,
	scale       REAL NOT NULL DEFAULT 1,
	score       REAL NOT NULL DEFAULT 0,
	error       TEXT NOT NULL DEFAULT '',
	log         TEXT NOT NULL DEFAULT ''
)`,
		`CREATE INDEX jobs_status ON jobs (status, id)`,
		// A single row: the JSON settings.Settings.
		`CREATE TABLE settings (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	value      TEXT NOT NULL,
	updated_at TIMESTAMP NOT NULL
)`,
	},
	{
		// A single row: the summary.State.
		`CREATE TABLE summary (
	id       INTEGER PRIMARY KEY CHECK (id = 1),
	at       TEXT NOT NULL,
	since    TIMESTAMP NOT NULL,
	last_job INTEGER NOT NULL
)`,
	},
}

// Store is a SQLite database of sync jobs.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens, creating it if needed, the SQLite database at path.
func Open(ctx context.Context, path string) (*Store, error) {
	// The settings hold the bot token: a new database is made readable by
	// its owner only, and SQLite gives its -wal and -shm files the same
	// mode. If this fails, opening the database below reports why.
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600); err == nil {
		_ = f.Close() // Nothing was written.
	}

	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("store: opening %s: %w", path, err)
	}
	// SQLite allows one writer at a time; a single connection avoids
	// SQLITE_BUSY errors altogether.
	db.SetMaxOpenConns(1)

	if err := migrate(ctx, db); err != nil {
		return nil, errors.Join(fmt.Errorf("store: initializing %s: %w", path, err), db.Close())
	}
	return &Store{db: db, now: time.Now}, nil
}

// migrate runs the migrations db has not run yet, each in a transaction.
func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for ; version < len(migrations); version++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// PRAGMA statements take no parameters.
		for _, stmt := range append(migrations[version], fmt.Sprintf(`PRAGMA user_version = %d`, version+1)) {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return errors.Join(fmt.Errorf("migrating to version %d: %w", version+1, err), tx.Rollback())
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error {
	return s.db.Close()
}

// AddJob queues a job syncing the given subtitles with video, and returns
// it, unless a job of the same subtitles is queued already: it returns that
// one then, with video as the one to sync with, and false.
func (s *Store) AddJob(ctx context.Context, subtitles, video string) (job.Job, bool, error) {
	var (
		j     job.Job
		added bool
	)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE status = ? AND subtitles = ? ORDER BY id LIMIT 1`, job.Queued, subtitles).Scan(&id)
		switch {
		case err == nil:
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET video = ? WHERE id = ?`, video, id); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
			res, err := tx.ExecContext(ctx, `INSERT INTO jobs (subtitles, video, status, created_at) VALUES (?, ?, ?, ?)`,
				subtitles, video, job.Queued, s.now().UTC())
			if err != nil {
				return err
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
			added = true
		default:
			return err
		}
		j, err = scanJob(tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id))
		return err
	})
	if err != nil {
		return job.Job{}, false, fmt.Errorf("store: adding a job: %w", err)
	}
	return j, added, nil
}

// Job returns the job with the given ID, with its log. It reports false when
// there is none.
func (s *Store) Job(ctx context.Context, id int64) (job.Job, string, bool, error) {
	var log string
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+`, log FROM jobs WHERE id = ?`, id), &log)
	if errors.Is(err, sql.ErrNoRows) {
		return job.Job{}, "", false, nil
	}
	if err != nil {
		return job.Job{}, "", false, fmt.Errorf("store: job %d: %w", id, err)
	}
	return j, log, true, nil
}

// Filter selects jobs to list.
type Filter struct {
	// Before lists the jobs older than the one with that ID, unless 0.
	Before int64
	// Limit bounds how many jobs are listed.
	Limit int
	// Status lists only the jobs with that status, unless empty.
	Status job.Status
	// Search lists only the jobs whose video or subtitles path contains it,
	// ignoring case, unless empty.
	Search string
}

// Jobs returns the jobs f selects, newest first, without their logs. It
// reports whether there are more after them.
func (s *Store) Jobs(ctx context.Context, f Filter) ([]job.Job, bool, error) {
	var (
		where []string
		args  []any
	)
	if f.Before > 0 {
		where = append(where, `id < ?`)
		args = append(args, f.Before)
	}
	if f.Status != "" {
		where = append(where, `status = ?`)
		args = append(args, f.Status)
	}
	if q := strings.TrimSpace(f.Search); q != "" {
		where = append(where, `(video LIKE ? ESCAPE '\' OR subtitles LIKE ? ESCAPE '\')`)
		pattern := "%" + likeEscaper.Replace(q) + "%"
		args = append(args, pattern, pattern)
	}
	query := `SELECT ` + jobColumns + ` FROM jobs`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, f.Limit+1)

	jobs, err := s.list(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	more := len(jobs) > f.Limit
	return jobs[:min(len(jobs), f.Limit)], more, nil
}

// list returns the jobs whose jobColumns query selects.
func (s *Store) list(ctx context.Context, query string, args ...any) ([]job.Job, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: listing jobs: %w", err)
	}
	defer rows.Close()
	jobs := []job.Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: listing jobs: %w", err)
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: listing jobs: %w", err)
	}
	return jobs, nil
}

// FinishedAfter returns the jobs done or failed whose ID is above id, by ID,
// without their logs.
func (s *Store) FinishedAfter(ctx context.Context, id int64) ([]job.Job, error) {
	return s.list(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id > ? AND status IN (?, ?) ORDER BY id`, id, job.Done, job.Failed)
}

// LastFinished returns the ID of the last job done or failed, or 0 when none
// is.
func (s *Store) LastFinished(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM jobs WHERE status IN (?, ?)`, job.Done, job.Failed).Scan(&id); err != nil {
		return 0, fmt.Errorf("store: last finished job: %w", err)
	}
	return id, nil
}

// likeEscaper escapes the wildcards of LIKE patterns, with '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// NextQueued returns the job queued first. It reports false when none is.
func (s *Store) NextQueued(ctx context.Context) (job.Job, bool, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE status = ? ORDER BY id LIMIT 1`, job.Queued))
	if errors.Is(err, sql.ErrNoRows) {
		return job.Job{}, false, nil
	}
	if err != nil {
		return job.Job{}, false, fmt.Errorf("store: next job: %w", err)
	}
	return j, true, nil
}

// CountQueued returns how many jobs are queued.
func (s *Store) CountQueued(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM jobs WHERE status = ?`, job.Queued).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: counting jobs: %w", err)
	}
	return n, nil
}

// StartJob marks the queued job with the given ID as running, counts the
// attempt, and returns it. It reports false when it is not queued, e.g.
// canceled meanwhile.
func (s *Store) StartJob(ctx context.Context, id int64) (job.Job, bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET status = ?, started_at = ?, finished_at = NULL, attempts = attempts + 1 WHERE id = ? AND status = ?`,
		job.Running, s.now().UTC(), id, job.Queued)
	if err != nil {
		return job.Job{}, false, fmt.Errorf("store: starting job %d: %w", id, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return job.Job{}, false, err
	}
	j, _, _, err := s.Job(ctx, id)
	return j, err == nil, err
}

// FinishJob records how the running job j finished, as j says, with the log
// of its run.
func (s *Store) FinishJob(ctx context.Context, j job.Job, log string) error {
	r := j.Result
	if r.Scale == 0 {
		r.Scale = 1
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET status = ?, finished_at = ?, reference = ?, offset_ms = ?, scale = ?, score = ?, error = ?, log = ? WHERE id = ?`,
		j.Status, j.FinishedAt.UTC(), string(r.Reference), r.Offset.Milliseconds(), r.Scale, r.Score, j.Error, log, j.ID,
	); err != nil {
		return fmt.Errorf("store: finishing job %d: %w", j.ID, err)
	}
	return nil
}

// RequeueJob queues the running job with the given ID again, after its run
// was cut short.
func (s *Store) RequeueJob(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ? WHERE id = ? AND status = ?`, job.Queued, id, job.Running); err != nil {
		return fmt.Errorf("store: queuing job %d again: %w", id, err)
	}
	return nil
}

// CancelQueued cancels the job with the given ID if it is queued, and
// returns it. It reports false when there is no such job, and returns it
// unchanged when it is not queued.
func (s *Store) CancelQueued(ctx context.Context, id int64) (job.Job, bool, error) {
	if _, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, finished_at = ? WHERE id = ? AND status = ?`,
		job.Canceled, s.now().UTC(), id, job.Queued); err != nil {
		return job.Job{}, false, fmt.Errorf("store: canceling job %d: %w", id, err)
	}
	j, _, found, err := s.Job(ctx, id)
	return j, found, err
}

// RecoverInterrupted queues again the jobs left running when syncharr
// stopped, unless they were attempted maxAttempts times already: those
// fail. It returns the jobs queued again and those failed.
func (s *Store) RecoverInterrupted(ctx context.Context, maxAttempts int) (queued, failed int, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, finished_at = ?, error = ? WHERE status = ? AND attempts >= ?`,
			job.Failed, s.now().UTC(), fmt.Sprintf("syncharr stopped during each of its %d attempts", maxAttempts), job.Running, maxAttempts)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		failed = int(n)
		if res, err = tx.ExecContext(ctx, `UPDATE jobs SET status = ? WHERE status = ?`, job.Queued, job.Running); err != nil {
			return err
		}
		n, err = res.RowsAffected()
		queued = int(n)
		return err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("store: recovering interrupted jobs: %w", err)
	}
	return queued, failed, nil
}

// Settings returns the settings saved last. A field that the version of
// syncharr that saved them did not have yet takes its default. It reports
// false when no settings were ever saved.
func (s *Store) Settings(ctx context.Context) (settings.Settings, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE id = 1`).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return settings.Settings{}, false, nil
	}
	if err != nil {
		return settings.Settings{}, false, fmt.Errorf("store: loading settings: %w", err)
	}
	st := settings.Defaults()
	if err := json.Unmarshal([]byte(value), &st); err != nil {
		return settings.Settings{}, false, fmt.Errorf("store: decoding settings: %w", err)
	}
	return st, true, nil
}

// SaveSettings saves st in place of the settings saved before.
func (s *Store) SaveSettings(ctx context.Context, st settings.Settings) error {
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("store: saving settings: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO settings (id, value, updated_at) VALUES (1, ?, ?)
ON CONFLICT (id) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		string(b), s.now().UTC(),
	); err != nil {
		return fmt.Errorf("store: saving settings: %w", err)
	}
	return nil
}

// Summary returns what the daily summaries told, as saved last: zero when it
// never was.
func (s *Store) Summary(ctx context.Context) (summary.State, error) {
	var st summary.State
	err := s.db.QueryRowContext(ctx, `SELECT at, since, last_job FROM summary WHERE id = 1`).Scan(&st.At, &st.Since, &st.LastJob)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return summary.State{}, fmt.Errorf("store: loading the summary's state: %w", err)
	}
	// Saved in UTC, while the time of the summaries is a local one.
	st.Since = st.Since.Local()
	return st, nil
}

// SaveSummary saves st in place of the state saved before.
func (s *Store) SaveSummary(ctx context.Context, st summary.State) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO summary (id, at, since, last_job) VALUES (1, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET at = excluded.at, since = excluded.since, last_job = excluded.last_job`,
		st.At, st.Since.UTC(), st.LastJob,
	); err != nil {
		return fmt.Errorf("store: saving the summary's state: %w", err)
	}
	return nil
}

const jobColumns = `id, subtitles, video, status, created_at, started_at, finished_at, attempts, reference, offset_ms, scale, score, error`

// scanJob reads the jobColumns of a row, followed by extra columns into
// extra.
func scanJob(row interface{ Scan(...any) error }, extra ...any) (job.Job, error) {
	var (
		j                  job.Job
		status, reference  string
		started, finished  sql.NullTime
		offsetMilliseconds int64
	)
	dest := []any{
		&j.ID, &j.Subtitles, &j.Video, &status, &j.CreatedAt, &started, &finished, &j.Attempts,
		&reference, &offsetMilliseconds, &j.Result.Scale, &j.Result.Score, &j.Error,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return job.Job{}, err
	}
	j.Status = job.Status(status)
	j.Result.Reference = job.Reference(reference)
	j.Result.Offset = time.Duration(offsetMilliseconds) * time.Millisecond
	j.StartedAt = started.Time
	j.FinishedAt = finished.Time
	return j, nil
}

// inTx runs f in a transaction, which is committed when f succeeds.
func (s *Store) inTx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}
