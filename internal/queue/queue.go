// Package queue syncs the subtitles it is asked to, one job at a time, in
// the order asked, and tells how each sync went.
//
// A sync never writes over subtitles it can't vouch for: ffsubsync writes
// next to them, under a hidden name, and the result replaces them only once
// it succeeded, and only if they didn't change meanwhile.
package queue

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rrvieira/syncharr/internal/ffsubsync"
	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/store"
)

const (
	// Timeout bounds a sync. Reading the audio of a long 4K movie took
	// ffsubsync half an hour on the NAS.
	Timeout = 3 * time.Hour
	// MaxAttempts bounds how many times a job runs again after syncharr
	// stopped during its run, in case it was the cause.
	MaxAttempts = 3

	// retryDelay is how long to wait after the database failed.
	retryDelay = time.Minute
	// finishTimeout bounds recording a job, and telling about it, once
	// syncharr is stopping.
	finishTimeout = 30 * time.Second
)

var (
	ErrNotFound = errors.New("no such job")
	// ErrFinished is returned when canceling a job that is over.
	ErrFinished = errors.New("the job is over")
	// ErrNotFinished is returned when retrying a job that isn't over.
	ErrNotFinished = errors.New("the job isn't over")
)

// Store keeps the jobs.
type Store interface {
	AddJob(ctx context.Context, subtitles, video string) (job.Job, bool, error)
	Job(ctx context.Context, id int64) (job.Job, string, bool, error)
	Jobs(ctx context.Context, f store.Filter) ([]job.Job, bool, error)
	NextQueued(ctx context.Context) (job.Job, bool, error)
	CountQueued(ctx context.Context) (int, error)
	StartJob(ctx context.Context, id int64) (job.Job, bool, error)
	FinishJob(ctx context.Context, j job.Job, log string) error
	RequeueJob(ctx context.Context, id int64) error
	CancelQueued(ctx context.Context, id int64) (job.Job, bool, error)
	RecoverInterrupted(ctx context.Context, maxAttempts int) (queued, failed int, err error)
}

// Syncer syncs subtitles: ffsubsync.Runner.
type Syncer interface {
	Sync(ctx context.Context, req ffsubsync.Request, progress func(ffsubsync.Progress)) (job.Result, string, error)
}

// Notifier tells how a job went.
type Notifier interface {
	Notify(ctx context.Context, j job.Job) error
}

// Config is what the settings set.
type Config struct {
	// Notifier tells how each job went as it ends, unless nil.
	Notifier Notifier
	// OnlyFailures limits that to the jobs that failed.
	OnlyFailures bool
	// MaxOffset is how far, at most, subtitles are shifted.
	MaxOffset time.Duration
}

// Status is what the queue is up to.
type Status struct {
	// Running is the job running, if any.
	Running *Running
	Queued  int
}

// Running is a job running, and how far it got.
type Running struct {
	Job      job.Job
	Progress ffsubsync.Progress
}

// Queue runs the jobs. Run runs them, while the other methods can be called
// at any time.
type Queue struct {
	store  Store
	syncer Syncer
	logger *slog.Logger

	now     func() time.Time
	timeout time.Duration
	wake    chan struct{}

	mu      sync.Mutex
	config  Config
	current *current
}

// current is the job running.
type current struct {
	job      job.Job
	progress ffsubsync.Progress
	cancel   context.CancelFunc
	// canceled is set when the job was canceled, rather than syncharr
	// stopping.
	canceled bool
	// done is closed once the job is recorded as finished.
	done chan struct{}
}

// New returns a Queue of the jobs in st, which syncer syncs. It takes the
// configuration of the default settings until Configure.
func New(st Store, syncer Syncer, logger *slog.Logger) *Queue {
	return &Queue{
		store:   st,
		syncer:  syncer,
		logger:  logger,
		now:     time.Now,
		timeout: Timeout,
		wake:    make(chan struct{}, 1),
		config:  Config{MaxOffset: time.Minute},
	}
}

// Configure sets the configuration of the jobs that start from now on, and
// how those that end are told, the one running included: either as it ends or
// in a summary, but not in both.
func (q *Queue) Configure(cfg Config) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.config = cfg
}

// Add queues a job syncing the subtitles with the video at the given paths,
// and returns it. When a job of the same subtitles is queued already, it
// returns that one instead, to sync with video, and false. It returns
// job.Problems when the paths can't be synced.
func (q *Queue) Add(ctx context.Context, subtitles, video string) (job.Job, bool, error) {
	subtitles, video = clean(subtitles), clean(video)
	if p := checkPaths(subtitles, video); len(p) > 0 {
		return job.Job{}, false, p
	}
	j, added, err := q.store.AddJob(ctx, subtitles, video)
	if err != nil {
		return job.Job{}, false, err
	}
	if added {
		q.logger.Info("sync queued", "id", j.ID, "subtitles", j.Subtitles, "video", j.Video)
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
	return j, added, nil
}

// Retry queues the job with the given ID again, as Add does, once it is
// over.
func (q *Queue) Retry(ctx context.Context, id int64) (job.Job, bool, error) {
	j, _, found, err := q.store.Job(ctx, id)
	switch {
	case err != nil:
		return job.Job{}, false, err
	case !found:
		return job.Job{}, false, ErrNotFound
	case !j.Status.Finished():
		return job.Job{}, false, ErrNotFinished
	}
	return q.Add(ctx, j.Subtitles, j.Video)
}

// Cancel cancels the job with the given ID, and returns it. A running job is
// stopped, and Cancel returns once it is.
func (q *Queue) Cancel(ctx context.Context, id int64) (job.Job, error) {
	// A queued job may start meanwhile: it is stopped then.
	for range 2 {
		q.mu.Lock()
		cur := q.current
		if cur != nil && cur.job.ID == id {
			cur.canceled = true
			cur.cancel()
		}
		q.mu.Unlock()
		if cur != nil && cur.job.ID == id {
			select {
			case <-cur.done:
			case <-ctx.Done():
				return job.Job{}, ctx.Err()
			}
			j, _, _, err := q.store.Job(ctx, id)
			return j, err
		}

		j, found, err := q.store.CancelQueued(ctx, id)
		switch {
		case err != nil:
			return job.Job{}, err
		case !found:
			return job.Job{}, ErrNotFound
		case j.Status == job.Canceled:
			q.logger.Info("sync canceled", "id", id)
			return j, nil
		case j.Status != job.Running:
			return j, ErrFinished
		}
	}
	return job.Job{}, errors.New("the job could not be stopped")
}

// Job returns the job with the given ID, and its log.
func (q *Queue) Job(ctx context.Context, id int64) (job.Job, string, error) {
	j, log, found, err := q.store.Job(ctx, id)
	if err == nil && !found {
		err = ErrNotFound
	}
	return j, log, err
}

// Jobs returns the jobs f selects, newest first, and whether there are more.
func (q *Queue) Jobs(ctx context.Context, f store.Filter) ([]job.Job, bool, error) {
	return q.store.Jobs(ctx, f)
}

// Status returns what the queue is up to.
func (q *Queue) Status(ctx context.Context) (Status, error) {
	n, err := q.store.CountQueued(ctx)
	if err != nil {
		return Status{}, err
	}
	st := Status{Queued: n}
	q.mu.Lock()
	defer q.mu.Unlock()
	if c := q.current; c != nil {
		st.Running = &Running{Job: c.job, Progress: c.progress}
	}
	return st, nil
}

// Run runs the jobs queued, one at a time, until ctx is done. A job running
// then is queued again, to run on the next start.
func (q *Queue) Run(ctx context.Context) error {
	queued, failed, err := q.store.RecoverInterrupted(ctx, MaxAttempts)
	if err != nil {
		return err
	}
	if queued+failed > 0 {
		q.logger.Warn("syncharr stopped while syncing", "queued_again", queued, "failed", failed)
	}
	for {
		j, ok, err := q.store.NextQueued(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			q.logger.Error("finding the next job", "error", err)
			q.sleep(ctx, retryDelay)
		case !ok:
			select {
			case <-ctx.Done():
			case <-q.wake:
			}
		default:
			if err := q.run(ctx, j); err != nil && ctx.Err() == nil {
				q.logger.Error("starting a job", "id", j.ID, "error", err)
				q.sleep(ctx, retryDelay)
			}
		}
	}
}

// sleep waits for d, or until ctx is done.
func (q *Queue) sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// run runs the queued job, records how it went, and tells about it. It
// fails when the job can't be started.
func (q *Queue) run(ctx context.Context, queued job.Job) error {
	// The job is current before it starts, so that Cancel finds it in
	// either state.
	runCtx, cancel := context.WithTimeout(ctx, q.timeout)
	cur := &current{
		job:      queued,
		progress: ffsubsync.Progress{Phase: ffsubsync.Starting, Percent: -1},
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	q.mu.Lock()
	maxOffset := q.config.MaxOffset
	q.current = cur
	q.mu.Unlock()
	defer func() {
		cancel()
		q.mu.Lock()
		q.current = nil
		q.mu.Unlock()
		close(cur.done)
	}()

	j, ok, err := q.store.StartJob(ctx, queued.ID)
	if err != nil || !ok {
		return err // Not ok: canceled meanwhile.
	}
	q.mu.Lock()
	cur.job = j
	q.mu.Unlock()

	q.logger.Info("syncing", "id", j.ID, "subtitles", j.Subtitles, "video", j.Video, "attempt", j.Attempts)
	res, log, err := q.sync(runCtx, j, maxOffset, func(p ffsubsync.Progress) {
		q.mu.Lock()
		cur.progress = p
		q.mu.Unlock()
	})

	// What follows must be done even when syncharr is stopping.
	after, stop := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer stop()
	q.mu.Lock()
	canceled := cur.canceled && err != nil
	q.mu.Unlock()
	if err != nil && ctx.Err() != nil && !canceled {
		if err := q.store.RequeueJob(after, j.ID); err != nil {
			q.logger.Error("queuing a job cut short again", "id", j.ID, "error", err)
			return nil
		}
		q.logger.Info("sync cut short, it runs again on the next start", "id", j.ID)
		return nil
	}

	j.FinishedAt = q.now()
	switch {
	case canceled:
		j.Status = job.Canceled
	case err != nil:
		j.Status = job.Failed
		j.Error = q.describe(err)
	default:
		j.Status = job.Done
		j.Result = res
	}
	if err := q.store.FinishJob(after, j, log); err != nil {
		q.logger.Error("recording a finished job", "id", j.ID, "error", err)
	}
	switch j.Status {
	case job.Done:
		q.logger.Info("synced", "id", j.ID, "changed", res.Changed(), "offset", res.Offset, "scale", res.Scale,
			"reference", res.Reference, "took", j.Duration().Round(time.Second))
	case job.Failed:
		q.logger.Warn("sync failed", "id", j.ID, "error", j.Error)
	case job.Canceled:
		q.logger.Info("sync canceled", "id", j.ID)
	}
	q.notify(after, j)
	return nil
}

// sync syncs the subtitles of j, and replaces them with the result.
func (q *Queue) sync(ctx context.Context, j job.Job, maxOffset time.Duration, progress func(ffsubsync.Progress)) (job.Result, string, error) {
	before, err := os.Stat(j.Subtitles)
	if err != nil {
		return job.Result{}, "", fileError("the subtitles", "the subtitles no longer exist", err)
	}
	if _, err := os.Stat(j.Video); err != nil {
		return job.Result{}, "", fileError("the video", "the video no longer exists", err)
	}

	// Next to the subtitles, the result replaces them in a single rename.
	// Hidden, and not named after the video, it is left alone by Plex and
	// Bazarr meanwhile. Creating it first tells right away whether the
	// folder can be written to.
	tmp := filepath.Join(filepath.Dir(j.Subtitles), fmt.Sprintf(".syncharr-%d.%s", j.ID, filepath.Base(j.Subtitles)))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return job.Result{}, "", fmt.Errorf("the synced subtitles can't be written next to them: %s", reason(err))
	}
	_ = f.Close() // Nothing was written.
	defer func() {
		if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
			q.logger.Warn("removing a temporary file", "path", tmp, "error", err)
		}
	}()

	res, log, err := q.syncer.Sync(ctx, ffsubsync.Request{
		Video:     j.Video,
		Subtitles: j.Subtitles,
		Output:    tmp,
		MaxOffset: maxOffset,
	}, progress)
	if err != nil {
		return job.Result{}, log, err
	}
	if !res.Changed() {
		return res, log, nil
	}

	now, err := os.Stat(j.Subtitles)
	if err != nil {
		return job.Result{}, log, fileError("the subtitles", "the subtitles no longer exist", err)
	}
	if now.Size() != before.Size() || !now.ModTime().Equal(before.ModTime()) {
		return job.Result{}, log, errors.New("the subtitles changed while being synced, so they were left as they are")
	}
	if err := os.Chmod(tmp, before.Mode().Perm()); err != nil {
		return job.Result{}, log, fmt.Errorf("the synced subtitles can't be given the mode of the original: %s", reason(err))
	}
	if err := os.Rename(tmp, j.Subtitles); err != nil {
		return job.Result{}, log, fmt.Errorf("the subtitles can't be replaced: %s", reason(err))
	}
	return res, log, nil
}

// describe tells people why a job failed with err.
func (q *Queue) describe(err error) string {
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		limit := q.timeout.String()
		if q.timeout%time.Hour == 0 {
			limit = fmt.Sprintf("%d hours", q.timeout/time.Hour)
		}
		msg = fmt.Sprintf("it took longer than %s, so it was stopped", limit)
	case errors.Is(err, ffsubsync.ErrNotInstalled):
		msg = "ffsubsync, which syncs the subtitles, is not installed"
	}
	switch {
	case msg == "":
		return "The sync failed"
	case strings.HasPrefix(msg, "ffsubsync"):
		return msg // A name, kept as it is written.
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

// notify tells how j went, as the configuration says.
func (q *Queue) notify(ctx context.Context, j job.Job) {
	q.mu.Lock()
	cfg := q.config
	q.mu.Unlock()
	if cfg.Notifier == nil || j.Status == job.Canceled || (cfg.OnlyFailures && j.Status != job.Failed) {
		return
	}
	if err := cfg.Notifier.Notify(ctx, j); err != nil {
		q.logger.Warn("telling how a sync went", "id", j.ID, "error", err)
	}
}

// clean returns path cleaned, unless empty, so that a file is always named
// the same.
func clean(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// checkPaths tells what keeps the subtitles and the video at the given
// paths from being synced.
func checkPaths(subtitles, video string) job.Problems {
	p := job.Problems{}
	if subtitles != "" && filepath.IsAbs(subtitles) && !job.IsSubtitles(subtitles) {
		p["subtitles"] = "Not subtitles that syncharr syncs: " + strings.Join(job.SubtitleFormats, ", ")
	}
	checkFile(p, "subtitles", subtitles)
	checkFile(p, "video", video)
	return p
}

func checkFile(p job.Problems, field, path string) {
	if _, ok := p[field]; ok {
		return
	}
	switch {
	case path == "":
		p[field] = "Required"
		return
	case !filepath.IsAbs(path):
		p[field] = "Enter the absolute path of the file, as syncharr sees it"
		return
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p[field] = "No such file here: is the media folder mounted at the same path as in Bazarr?"
	case err != nil:
		p[field] = "The file can't be read: " + reason(err)
	case !info.Mode().IsRegular():
		p[field] = "Not a file"
	}
}

// fileError tells that the file of what can no longer be read, saying gone
// when it no longer exists.
func fileError(what, gone string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New(gone)
	}
	return fmt.Errorf("%s can't be read: %s", what, reason(err))
}

// reason returns what err says, without the paths of the files involved,
// which the job tells already.
func reason(err error) string {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err.Error()
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		return le.Err.Error()
	}
	return err.Error()
}
