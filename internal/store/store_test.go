package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/settings"
	"github.com/rrvieira/syncharr/internal/summary"
)

func open(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "syncharr.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	clock := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}
	return s
}

func add(t *testing.T, s *Store, subtitles, video string) job.Job {
	t.Helper()
	j, added, err := s.AddJob(context.Background(), subtitles, video)
	if err != nil {
		t.Fatal(err)
	}
	if !added {
		t.Fatalf("AddJob(%q) found a queued job", subtitles)
	}
	return j
}

func TestOpenTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "syncharr.db")
	for range 2 {
		s, err := Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("database mode = %o, want 600", mode)
	}
}

func TestJobLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	a := add(t, s, "/m/a.pt.srt", "/m/a.mkv")
	if a.Status != job.Queued || a.ID == 0 || a.CreatedAt.IsZero() {
		t.Fatalf("AddJob() = %+v", a)
	}
	// Asked again while queued: the same job, with the latest video.
	again, added, err := s.AddJob(ctx, "/m/a.pt.srt", "/m/a2.mkv")
	if err != nil || added || again.ID != a.ID || again.Video != "/m/a2.mkv" {
		t.Fatalf("AddJob() again = %+v, %t, %v", again, added, err)
	}
	b := add(t, s, "/m/b.pt.srt", "/m/b.mkv")

	next, ok, err := s.NextQueued(ctx)
	if err != nil || !ok || next.ID != a.ID {
		t.Fatalf("NextQueued() = %+v, %t, %v, want job %d", next, ok, err, a.ID)
	}
	if n, _ := s.CountQueued(ctx); n != 2 {
		t.Errorf("CountQueued() = %d, want 2", n)
	}

	running, ok, err := s.StartJob(ctx, a.ID)
	if err != nil || !ok || running.Status != job.Running || running.Attempts != 1 || running.StartedAt.IsZero() {
		t.Fatalf("StartJob() = %+v, %t, %v", running, ok, err)
	}
	if _, ok, _ := s.StartJob(ctx, a.ID); ok {
		t.Error("StartJob() started a running job")
	}
	// Asked again while running: a new job, to run after.
	c := add(t, s, "/m/a.pt.srt", "/m/a2.mkv")

	running.Status = job.Done
	running.FinishedAt = running.StartedAt.Add(38 * time.Second)
	running.Result = job.Result{Reference: job.EmbeddedSubtitles, Offset: -3150 * time.Millisecond, Scale: 1.001, Score: 7226}
	if err := s.FinishJob(ctx, running, "the log\n"); err != nil {
		t.Fatal(err)
	}
	done, log, found, err := s.Job(ctx, a.ID)
	if err != nil || !found {
		t.Fatalf("Job() = %v, %t", err, found)
	}
	if done.Status != job.Done || done.Result != running.Result || done.Duration() != 38*time.Second || log != "the log\n" {
		t.Errorf("Job() = %+v, %q", done, log)
	}

	canceled, found, err := s.CancelQueued(ctx, b.ID)
	if err != nil || !found || canceled.Status != job.Canceled || canceled.FinishedAt.IsZero() {
		t.Errorf("CancelQueued() = %+v, %t, %v", canceled, found, err)
	}
	if same, _, _ := s.CancelQueued(ctx, a.ID); same.Status != job.Done {
		t.Errorf("CancelQueued() of a finished job = %+v", same)
	}
	if _, found, _ := s.CancelQueued(ctx, 999); found {
		t.Error("CancelQueued() found a job that doesn't exist")
	}

	if next, _, _ := s.NextQueued(ctx); next.ID != c.ID {
		t.Errorf("NextQueued() = %d, want %d", next.ID, c.ID)
	}
}

func TestRecoverInterrupted(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	once := add(t, s, "/m/once.srt", "/m/once.mkv")
	thrice := add(t, s, "/m/thrice.srt", "/m/thrice.mkv")
	if _, _, err := s.StartJob(ctx, once.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, _, err := s.StartJob(ctx, thrice.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.RequeueJob(ctx, thrice.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.StartJob(ctx, thrice.ID); err != nil {
		t.Fatal(err)
	}

	queued, failed, err := s.RecoverInterrupted(ctx, 3)
	if err != nil || queued != 1 || failed != 1 {
		t.Fatalf("RecoverInterrupted() = %d, %d, %v, want 1 queued and 1 failed", queued, failed, err)
	}
	if j, _, _, _ := s.Job(ctx, once.ID); j.Status != job.Queued {
		t.Errorf("job run once is %s, want queued", j.Status)
	}
	if j, _, _, _ := s.Job(ctx, thrice.ID); j.Status != job.Failed || j.Error == "" {
		t.Errorf("job run 4 times = %+v, want failed", j)
	}
}

func TestJobs(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	var ids []int64
	for _, name := range []string{"Alpha", "Beta", "Gamma 100%", "Delta_1"} {
		ids = append(ids, add(t, s, "/m/"+name+".pt.srt", "/m/"+name+".mkv").ID)
	}
	if _, _, err := s.CancelQueued(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}

	page, more, err := s.Jobs(ctx, Filter{Limit: 3})
	if err != nil || !more || len(page) != 3 || page[0].ID != ids[3] {
		t.Fatalf("Jobs() = %v, %t, %v", page, more, err)
	}
	rest, more, _ := s.Jobs(ctx, Filter{Limit: 3, Before: page[2].ID})
	if more || len(rest) != 1 || rest[0].ID != ids[0] {
		t.Errorf("Jobs() after = %v, %t", rest, more)
	}
	canceled, _, _ := s.Jobs(ctx, Filter{Limit: 10, Status: job.Canceled})
	if len(canceled) != 1 || canceled[0].ID != ids[1] {
		t.Errorf("Jobs() canceled = %v", canceled)
	}
	for q, want := range map[string]int64{"gamma": ids[2], "100%": ids[2], "a_1": ids[3]} {
		found, _, _ := s.Jobs(ctx, Filter{Limit: 10, Search: q})
		if len(found) != 1 || found[0].ID != want {
			t.Errorf("Jobs() searching %q = %v, want job %d", q, found, want)
		}
	}
}

func TestFinishedAfter(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if last, err := s.LastFinished(ctx); err != nil || last != 0 {
		t.Errorf("LastFinished() without jobs = %d, %v", last, err)
	}
	var ids []int64
	for i, status := range []job.Status{job.Done, job.Failed, job.Done, job.Canceled, job.Queued} {
		name := string(rune('a' + i))
		j := add(t, s, "/m/"+name+".srt", "/m/"+name+".mkv")
		ids = append(ids, j.ID)
		if status == job.Queued {
			continue
		}
		j.Status, j.FinishedAt = status, j.CreatedAt
		if err := s.FinishJob(ctx, j, "the log"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.FinishedAfter(ctx, ids[0])
	if err != nil || len(got) != 2 || got[0].ID != ids[1] || got[1].ID != ids[2] {
		t.Errorf("FinishedAfter(%d) = %+v, %v, want jobs %v", ids[0], got, err, ids[1:3])
	}
	if last, err := s.LastFinished(ctx); err != nil || last != ids[2] {
		t.Errorf("LastFinished() = %d, %v, want %d", last, err, ids[2])
	}
}

func TestSummary(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if st, err := s.Summary(ctx); err != nil || st.At != "" || !st.Since.IsZero() || st.LastJob != 0 {
		t.Errorf("Summary() of a new database = %+v, %v", st, err)
	}
	want := summary.State{At: "09:00", Since: time.Date(2026, 12, 30, 9, 0, 0, 0, time.Local), LastJob: 7}
	for range 2 {
		want.LastJob++
		if err := s.SaveSummary(ctx, want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Summary(ctx); err != nil || got != want {
			t.Errorf("Summary() = %+v, %v, want %+v", got, err, want)
		}
	}
}

func TestSettings(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, found, err := s.Settings(ctx); err != nil || found {
		t.Fatalf("Settings() of a new database = %t, %v", found, err)
	}
	want := settings.Settings{Telegram: settings.Telegram{Token: "t", ChatID: "1"}, MaxOffsetSeconds: 120}
	if err := s.SaveSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.Settings(ctx)
	if err != nil || !found || got != want {
		t.Errorf("Settings() = %+v, %t, %v", got, found, err)
	}

	// A field missing from what an older version saved takes its default.
	if _, err := s.db.ExecContext(ctx, `UPDATE settings SET value = '{"telegram":{}}'`); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Settings(ctx); got.MaxOffsetSeconds != settings.Defaults().MaxOffsetSeconds {
		t.Errorf("Settings() = %+v, want the default max offset", got)
	}
}
