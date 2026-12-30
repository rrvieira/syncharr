package queue

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rrvieira/syncharr/internal/ffsubsync"
	"github.com/rrvieira/syncharr/internal/ffsubsync/ffsubsynctest"
	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/store"
)

func TestMain(m *testing.M) {
	ffsubsynctest.Main()
	os.Exit(m.Run())
}

const original = "1\n00:00:07,200 --> 00:00:10,419\nBoa noite.\n"

// notifier records the jobs it is told about.
type notifier struct {
	mu   sync.Mutex
	jobs []job.Job
	err  error
}

func (n *notifier) Notify(_ context.Context, j job.Job) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.jobs = append(n.jobs, j)
	return n.err
}

func (n *notifier) told() []job.Job {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]job.Job(nil), n.jobs...)
}

// syncerFunc is a Syncer.
type syncerFunc func(ctx context.Context, req ffsubsync.Request, progress func(ffsubsync.Progress)) (job.Result, string, error)

func (f syncerFunc) Sync(ctx context.Context, req ffsubsync.Request, progress func(ffsubsync.Progress)) (job.Result, string, error) {
	return f(ctx, req, progress)
}

type fixture struct {
	t        *testing.T
	q        *Queue
	store    *store.Store
	notifier *notifier
	dir      string
}

// newFixture returns a queue of jobs synced by the fake ffsubsync, unless
// syncer is given, which tells the notifier about them.
func newFixture(t *testing.T, syncer Syncer) *fixture {
	t.Setenv(ffsubsynctest.Env())
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "syncharr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if syncer == nil {
		syncer = ffsubsync.Runner{Path: os.Args[0]}
	}
	n := &notifier{}
	q := New(st, syncer, slog.New(slog.NewTextHandler(io.Discard, nil)))
	q.Configure(Config{Notifier: n, MaxOffset: time.Minute})
	return &fixture{t: t, q: q, store: st, notifier: n, dir: t.TempDir()}
}

// media writes a video playing the fake ffsubsync's scenario, and its
// Portuguese subtitles, and returns their paths.
func (f *fixture) media(scenario string) (subtitles, video string) {
	f.t.Helper()
	base := filepath.Join(f.dir, "Night Shift (2026) {imdb-tt0000001} ["+scenario+"]")
	video, subtitles = base+".mkv", base+".pt.srt"
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(subtitles, []byte(original), 0o664); err != nil {
		f.t.Fatal(err)
	}
	// As Bazarr leaves them, with a umask of 002.
	if err := os.Chmod(subtitles, 0o664); err != nil {
		f.t.Fatal(err)
	}
	return subtitles, video
}

func (f *fixture) add(subtitles, video string) job.Job {
	f.t.Helper()
	j, added, err := f.q.Add(context.Background(), subtitles, video)
	if err != nil {
		f.t.Fatal(err)
	}
	if !added {
		f.t.Fatalf("Add(%q) found a queued job", subtitles)
	}
	return j
}

// start runs the queue until the test ends.
func (f *fixture) start() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.q.Run(ctx) }()
	f.t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			f.t.Errorf("Run() = %v", err)
		}
	})
}

// wait waits for the job with the given ID to finish, and returns it with
// its log.
func (f *fixture) wait(id int64) (job.Job, string) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		j, log, err := f.q.Job(context.Background(), id)
		if err != nil {
			f.t.Fatal(err)
		}
		if j.Status.Finished() {
			return j, log
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("job %d did not finish", id)
	return job.Job{}, ""
}

func (f *fixture) leftovers() []string {
	f.t.Helper()
	names, err := filepath.Glob(filepath.Join(f.dir, ".syncharr-*"))
	if err != nil {
		f.t.Fatal(err)
	}
	return names
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSyncReplacesTheSubtitles(t *testing.T) {
	f := newFixture(t, nil)
	f.start()
	sub, video := f.media(ffsubsynctest.Embedded)
	j, _ := f.wait(f.add(sub, video).ID)

	if j.Status != job.Done || j.Result.Reference != job.EmbeddedSubtitles || j.Result.Offset != -3160*time.Millisecond || j.Attempts != 1 {
		t.Fatalf("job = %+v", j)
	}
	if got := read(t, sub); got != ffsubsynctest.Synced+original {
		t.Errorf("subtitles = %q, want the synced ones", got)
	}
	info, err := os.Stat(sub)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o664 {
		t.Errorf("subtitles mode = %o, want the original's 664", mode)
	}
	if left := f.leftovers(); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}
	if told := f.notifier.told(); len(told) != 1 || told[0].ID != j.ID || told[0].Status != job.Done {
		t.Errorf("told %+v", told)
	}
}

func TestSyncLeavesSubtitlesInSyncAlone(t *testing.T) {
	f := newFixture(t, nil)
	f.start()
	sub, video := f.media(ffsubsynctest.InSync)
	j, _ := f.wait(f.add(sub, video).ID)
	if j.Status != job.Done || j.Result.Changed() {
		t.Fatalf("job = %+v", j)
	}
	if got := read(t, sub); got != original {
		t.Errorf("subtitles = %q, want them as they were", got)
	}
	if left := f.leftovers(); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}
}

func TestSyncFailures(t *testing.T) {
	tests := []struct {
		scenario, wantErr string
	}{
		{ffsubsynctest.NoAudio, "ffsubsync failed: Unable to detect speech."},
		{ffsubsynctest.NoSpeech, "No speech was found in the video's audio"},
		{ffsubsynctest.Empty, "No subtitles could be read from the file"},
	}
	for _, tt := range tests {
		t.Run(tt.scenario, func(t *testing.T) {
			f := newFixture(t, nil)
			f.start()
			sub, video := f.media(tt.scenario)
			j, log := f.wait(f.add(sub, video).ID)
			if j.Status != job.Failed || !strings.HasPrefix(j.Error, tt.wantErr) {
				t.Errorf("job = %+v, want failed with %q", j, tt.wantErr)
			}
			if log == "" {
				t.Error("the log of ffsubsync is not kept")
			}
			if got := read(t, sub); got != original {
				t.Errorf("subtitles = %q, want them as they were", got)
			}
			if left := f.leftovers(); len(left) > 0 {
				t.Errorf("files left behind: %v", left)
			}
			if told := f.notifier.told(); len(told) != 1 || told[0].Error != j.Error {
				t.Errorf("told %+v", told)
			}
		})
	}
}

func TestSyncLeavesSubtitlesChangedMeanwhile(t *testing.T) {
	f := newFixture(t, syncerFunc(func(_ context.Context, req ffsubsync.Request, _ func(ffsubsync.Progress)) (job.Result, string, error) {
		// Bazarr downloads better subtitles meanwhile.
		if err := os.WriteFile(req.Subtitles, []byte("newer subtitles, longer"), 0o664); err != nil {
			return job.Result{}, "", err
		}
		if err := os.WriteFile(req.Output, []byte("synced"), 0o644); err != nil {
			return job.Result{}, "", err
		}
		return job.Result{Reference: job.Audio, Offset: time.Second, Scale: 1}, "log", nil
	}))
	f.start()
	sub, video := f.media("")
	j, _ := f.wait(f.add(sub, video).ID)
	if j.Status != job.Failed || !strings.Contains(j.Error, "changed while being synced") {
		t.Errorf("job = %+v", j)
	}
	if got := read(t, sub); got != "newer subtitles, longer" {
		t.Errorf("subtitles = %q, want the newer ones", got)
	}
}

func TestOnlyFailuresAreTold(t *testing.T) {
	f := newFixture(t, nil)
	f.q.Configure(Config{Notifier: f.notifier, OnlyFailures: true, MaxOffset: time.Minute})
	f.start()
	sub, video := f.media(ffsubsynctest.Embedded)
	f.wait(f.add(sub, video).ID)
	sub, video = f.media(ffsubsynctest.NoAudio)
	failed, _ := f.wait(f.add(sub, video).ID)
	if told := f.notifier.told(); len(told) != 1 || told[0].ID != failed.ID {
		t.Errorf("told %+v, want only job %d", told, failed.ID)
	}
}

func TestToldAsConfiguredWhenItEnds(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	f := newFixture(t, syncerFunc(func(context.Context, ffsubsync.Request, func(ffsubsync.Progress)) (job.Result, string, error) {
		close(started)
		<-finish
		return job.Result{Scale: 1}, "", nil
	}))
	f.start()
	sub, video := f.media(ffsubsynctest.Embedded)
	id := f.add(sub, video).ID
	<-started
	// A summary will tell about it.
	f.q.Configure(Config{MaxOffset: time.Minute})
	close(finish)
	f.wait(id)
	// It is told, if at all, before the next one starts.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if st, err := f.q.Status(context.Background()); err != nil {
			t.Fatal(err)
		} else if st.Running == nil {
			break
		}
	}
	if told := f.notifier.told(); len(told) != 0 {
		t.Errorf("told %+v, want nothing", told)
	}
}

func TestNotifierFailureIsNoJobFailure(t *testing.T) {
	f := newFixture(t, nil)
	f.notifier.err = errors.New("telegram is down")
	f.start()
	sub, video := f.media(ffsubsynctest.Embedded)
	if j, _ := f.wait(f.add(sub, video).ID); j.Status != job.Done {
		t.Errorf("job = %+v", j)
	}
}

func TestAddChecksThePaths(t *testing.T) {
	f := newFixture(t, nil)
	sub, video := f.media(ffsubsynctest.Embedded)
	tests := []struct {
		subtitles, video string
		want             job.Problems
	}{
		{"", "", job.Problems{"subtitles": "Required", "video": "Required"}},
		{"{{subtitles}}", "{{episode}}", job.Problems{"subtitles": "Enter the absolute path of the file, as syncharr sees it", "video": "Enter the absolute path of the file, as syncharr sees it"}},
		{video, video, job.Problems{"subtitles": "Not subtitles that syncharr syncs: .srt, .ass, .ssa, .sub, .vtt"}},
		{filepath.Join(f.dir, "gone.srt"), f.dir, job.Problems{
			"subtitles": "No such file here: is the media folder mounted at the same path as in Bazarr?",
			"video":     "Not a file",
		}},
	}
	for _, tt := range tests {
		_, _, err := f.q.Add(context.Background(), tt.subtitles, tt.video)
		p, ok := errors.AsType[job.Problems](err)
		if !ok || len(p) != len(tt.want) {
			t.Errorf("Add(%q, %q) error = %v, want %v", tt.subtitles, tt.video, err, tt.want)
			continue
		}
		for field, msg := range tt.want {
			if p[field] != msg {
				t.Errorf("Add(%q, %q) problem of %s = %q, want %q", tt.subtitles, tt.video, field, p[field], msg)
			}
		}
	}

	// Paths are cleaned, so that the same file is always named the same.
	j, _, err := f.q.Add(context.Background(), filepath.Dir(sub)+"/./"+filepath.Base(sub), video)
	if err != nil || j.Subtitles != sub {
		t.Errorf("Add() = %+v, %v, want the path cleaned", j, err)
	}
	again, added, err := f.q.Add(context.Background(), sub, video)
	if err != nil || added || again.ID != j.ID {
		t.Errorf("Add() of queued subtitles = %+v, %t, %v, want job %d", again, added, err, j.ID)
	}
}

func TestCancelRunning(t *testing.T) {
	f := newFixture(t, nil)
	f.start()
	sub, video := f.media(ffsubsynctest.Slow)
	j := f.add(sub, video)
	next := f.add(f.media(ffsubsynctest.Embedded))

	waitFor(t, func() bool {
		st, err := f.q.Status(context.Background())
		return err == nil && st.Running != nil && st.Running.Job.ID == j.ID && st.Running.Progress.Phase == ffsubsync.ReadingSubtitles
	})
	canceled, err := f.q.Cancel(context.Background(), j.ID)
	if err != nil || canceled.Status != job.Canceled {
		t.Fatalf("Cancel() = %+v, %v", canceled, err)
	}
	if got := read(t, sub); got != original {
		t.Errorf("subtitles = %q, want them as they were", got)
	}
	if done, _ := f.wait(next.ID); done.Status != job.Done {
		t.Errorf("the next job = %+v", done)
	}
	if left := f.leftovers(); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}
	for _, told := range f.notifier.told() {
		if told.ID == j.ID {
			t.Errorf("told about the canceled job: %+v", told)
		}
	}
	if again, err := f.q.Cancel(context.Background(), j.ID); err != nil || again.Status != job.Canceled {
		t.Errorf("Cancel() again = %+v, %v, want it canceled still", again, err)
	}
	if _, err := f.q.Cancel(context.Background(), next.ID); !errors.Is(err, ErrFinished) {
		t.Errorf("Cancel() of a job done = %v, want ErrFinished", err)
	}
}

func TestCancelQueuedAndRetry(t *testing.T) {
	f := newFixture(t, nil)
	sub, video := f.media(ffsubsynctest.Embedded)
	j := f.add(sub, video)

	if _, _, err := f.q.Retry(context.Background(), j.ID); !errors.Is(err, ErrNotFinished) {
		t.Errorf("Retry() of a queued job = %v, want ErrNotFinished", err)
	}
	canceled, err := f.q.Cancel(context.Background(), j.ID)
	if err != nil || canceled.Status != job.Canceled {
		t.Fatalf("Cancel() = %+v, %v", canceled, err)
	}
	if _, err := f.q.Cancel(context.Background(), 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("Cancel() of no job = %v, want ErrNotFound", err)
	}

	retried, added, err := f.q.Retry(context.Background(), j.ID)
	if err != nil || !added || retried.ID == j.ID || retried.Subtitles != sub {
		t.Fatalf("Retry() = %+v, %t, %v", retried, added, err)
	}
	f.start()
	if done, _ := f.wait(retried.ID); done.Status != job.Done {
		t.Errorf("retried job = %+v", done)
	}
}

func TestStopRequeues(t *testing.T) {
	f := newFixture(t, nil)
	sub, video := f.media(ffsubsynctest.Slow)
	j := f.add(sub, video)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.q.Run(ctx) }()
	waitFor(t, func() bool {
		st, _ := f.q.Status(context.Background())
		return st.Running != nil && st.Running.Progress.Phase == ffsubsync.ReadingSubtitles
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() = %v", err)
	}
	stopped, _, err := f.q.Job(context.Background(), j.ID)
	if err != nil || stopped.Status != job.Queued || stopped.Attempts != 1 {
		t.Errorf("job cut short = %+v, %v, want queued again", stopped, err)
	}
	if len(f.notifier.told()) > 0 {
		t.Error("told about a job cut short")
	}
	if left := f.leftovers(); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}
}

func TestStatus(t *testing.T) {
	f := newFixture(t, nil)
	f.add(f.media(ffsubsynctest.Embedded))
	f.add(f.media(ffsubsynctest.Audio))
	st, err := f.q.Status(context.Background())
	if err != nil || st.Queued != 2 || st.Running != nil {
		t.Errorf("Status() = %+v, %v", st, err)
	}
}

func TestDescribe(t *testing.T) {
	q := New(nil, nil, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if got := q.describe(context.DeadlineExceeded); got != "It took longer than 3 hours, so it was stopped" {
		t.Errorf("describe(deadline) = %q", got)
	}
	if got := q.describe(ffsubsync.ErrNotInstalled); got != "ffsubsync, which syncs the subtitles, is not installed" {
		t.Errorf("describe(not installed) = %q", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
