// Package summary tells how the syncs went once a day, all in one message,
// instead of each as it ends.
package summary

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

const (
	// tick is how often it is checked whether a summary is due. The clock is
	// read each time, rather than waited on for hours, as it may be set
	// meanwhile.
	tick = time.Minute
	// rest is for how long nothing is tried after a failure.
	rest = 10 * time.Minute
	// clock is how a time of day is written.
	clock = "15:04"
)

// State is what was told already, for each sync to be told once, whenever
// syncharr stops and starts.
type State struct {
	// At is the time of day of the summaries, or "" while there are none.
	At string
	// Since is when the last one was made, or they were turned on, or their
	// time changed: the next is due the first time it is At after it.
	Since time.Time
	// LastJob is the ID of the last job told, or finished before they were
	// turned on. Jobs run in the order of their IDs, so those after it are
	// still to be told.
	LastJob int64
}

// Store keeps the jobs, and what was told of them.
type Store interface {
	Summary(ctx context.Context) (State, error)
	SaveSummary(ctx context.Context, st State) error
	// LastFinished returns the ID of the last job done or failed, or 0.
	LastFinished(ctx context.Context) (int64, error)
	// FinishedAfter returns the jobs done or failed whose ID is above id, by
	// ID.
	FinishedAfter(ctx context.Context, id int64) ([]job.Job, error)
}

// Sender sends a summary of jobs: telegram.Client.
type Sender interface {
	Summarize(ctx context.Context, jobs []job.Job) error
}

// Config is what the settings set.
type Config struct {
	// Sender sends the summaries, or is nil for none.
	Sender Sender
	// At is their time of day, as "09:00".
	At string
	// OnlyFailures limits them to the jobs that failed.
	OnlyFailures bool
}

// Summarizer sends the summaries, while Run runs.
type Summarizer struct {
	store  Store
	logger *slog.Logger
	now    func() time.Time
	wake   chan struct{}

	// state is as saved, and resting until when nothing is tried. Only Run
	// uses them.
	state   State
	resting time.Time

	mu     sync.Mutex
	config Config
	// changed is set until Run takes the configuration.
	changed bool
}

// New returns a Summarizer of the jobs in st, which sends nothing until
// Configure.
func New(st Store, logger *slog.Logger) *Summarizer {
	return &Summarizer{store: st, logger: logger, now: time.Now, wake: make(chan struct{}, 1)}
}

// Configure sets the configuration from now on.
func (s *Summarizer) Configure(cfg Config) {
	s.mu.Lock()
	s.config, s.changed = cfg, true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default: // It is about to be taken.
	}
}

// Run sends the summaries until ctx is done.
func (s *Summarizer) Run(ctx context.Context) error {
	st, err := s.store.Summary(ctx)
	if err != nil {
		return err
	}
	s.state = st
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.look(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-s.wake:
		}
	}
}

// look sends a summary if one is due. One missed, as syncharr wasn't running
// or Telegram didn't answer, is sent as soon as it can be.
func (s *Summarizer) look(ctx context.Context) {
	s.mu.Lock()
	cfg := s.config
	if s.changed {
		s.changed, s.resting = false, time.Time{}
	}
	s.mu.Unlock()
	now := s.now()
	if now.Before(s.resting) {
		return
	}
	if err := s.summarize(ctx, cfg, now); err != nil && ctx.Err() == nil {
		s.logger.Warn("telling how the syncs went, it is tried again later", "error", err, "in", rest)
		s.resting = now.Add(rest)
	}
}

func (s *Summarizer) summarize(ctx context.Context, cfg Config, now time.Time) error {
	if cfg.Sender == nil {
		if s.state.At == "" {
			return nil
		}
		return s.save(ctx, State{})
	}
	st := s.state
	if st.At == "" {
		// What finished before was told as it ended, or was not to be.
		last, err := s.store.LastFinished(ctx)
		if err != nil {
			return err
		}
		st.LastJob = last
	}
	if st.At != cfg.At {
		// Changed to a time that is past today, the first is tomorrow's.
		st.At, st.Since = cfg.At, now
	}
	if now.Before(next(st.Since, st.At)) {
		return s.save(ctx, st)
	}

	jobs, err := s.store.FinishedAfter(ctx, st.LastJob)
	if err != nil {
		return err
	}
	if told := toTell(jobs, cfg.OnlyFailures); len(told) > 0 {
		if err := cfg.Sender.Summarize(ctx, told); err != nil {
			return err
		}
		s.logger.Info("summary sent", "syncs", len(told))
	}
	st.Since = now
	if len(jobs) > 0 {
		st.LastJob = jobs[len(jobs)-1].ID
	}
	return s.save(ctx, st)
}

// save keeps st, if it changed. It is what holds from now on even when it
// can't be saved, or the same summary would be sent again and again.
func (s *Summarizer) save(ctx context.Context, st State) error {
	if st == s.state {
		return nil // The disks of a NAS may sleep.
	}
	s.state = st
	// What was sent was, whether syncharr is stopping or not.
	return s.store.SaveSummary(context.WithoutCancel(ctx), st)
}

// next returns the first time after t that it is at, in t's time zone.
func next(t time.Time, at string) time.Time {
	c, _ := time.Parse(clock, at) // The settings checked it.
	y, m, d := t.Date()
	n := time.Date(y, m, d, c.Hour(), c.Minute(), 0, 0, t.Location())
	if !n.After(t) {
		n = time.Date(y, m, d+1, c.Hour(), c.Minute(), 0, 0, t.Location())
	}
	return n
}

// toTell returns which of jobs, in the order they finished, a summary tells
// about: of those of the same subtitles, the last, as one that failed may
// have gone well when run again.
func toTell(jobs []job.Job, onlyFailures bool) []job.Job {
	last := make(map[string]int64, len(jobs))
	for _, j := range jobs {
		last[j.Subtitles] = j.ID
	}
	var told []job.Job
	for _, j := range jobs {
		if last[j.Subtitles] == j.ID && (!onlyFailures || j.Status == job.Failed) {
			told = append(told, j)
		}
	}
	return told
}
