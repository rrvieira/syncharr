package summary

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

// world is a Store and a Sender, with a clock of its own.
type world struct {
	t     *testing.T
	now   time.Time
	jobs  []job.Job
	saved State
	saves int
	sent  [][]int64 // the IDs of the jobs of each summary
	down  bool      // Telegram
	s     *Summarizer
}

func (w *world) Summary(context.Context) (State, error) { return w.saved, nil }

func (w *world) SaveSummary(_ context.Context, st State) error {
	w.saved = st
	w.saves++
	return nil
}

func (w *world) LastFinished(context.Context) (int64, error) {
	if len(w.jobs) == 0 {
		return 0, nil
	}
	return w.jobs[len(w.jobs)-1].ID, nil
}

func (w *world) FinishedAfter(_ context.Context, id int64) ([]job.Job, error) {
	return slices.DeleteFunc(slices.Clone(w.jobs), func(j job.Job) bool { return j.ID <= id }), nil
}

func (w *world) Summarize(_ context.Context, jobs []job.Job) error {
	if w.down {
		return errors.New("telegram is down")
	}
	var ids []int64
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	w.sent = append(w.sent, ids)
	return nil
}

// newWorld returns a world on 30 December, at 10:00.
func newWorld(t *testing.T) *world {
	w := &world{t: t, now: time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)}
	w.restart()
	return w
}

// restart starts syncharr again, not configured yet.
func (w *world) restart() {
	w.s = New(w, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.s.now = func() time.Time { return w.now }
	w.s.state = w.saved
}

func (w *world) configure(at string) {
	w.s.Configure(Config{Sender: w, At: at})
	w.s.look(context.Background())
}

// finish adds a finished job, of the subtitles of that name.
func (w *world) finish(status job.Status, subtitles string) {
	w.jobs = append(w.jobs, job.Job{ID: int64(len(w.jobs) + 1), Status: status, Subtitles: subtitles})
}

// until passes the time, minute by minute, until the given day of December
// and hour.
func (w *world) until(day, hour int) {
	for end := time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC); w.now.Before(end); {
		w.now = w.now.Add(time.Minute)
		w.s.look(context.Background())
	}
}

// want checks which summaries were sent since the last check.
func (w *world) want(sent ...[]int64) {
	w.t.Helper()
	if fmt.Sprint(w.sent) != fmt.Sprint(sent) {
		w.t.Errorf("at %s, sent the jobs %v, want %v", w.now.Format("2 Jan 15:04"), w.sent, sent)
	}
	w.sent = nil
}

func TestOnceADay(t *testing.T) {
	w := newWorld(t)
	w.finish(job.Done, "told as it ended")
	w.configure("09:00")
	w.finish(job.Done, "a")
	w.finish(job.Failed, "b")
	w.until(31, 8)
	w.want()
	w.finish(job.Done, "c")
	w.until(31, 9)
	w.want([]int64{2, 3, 4})
	w.finish(job.Done, "d")
	w.until(31, 23)
	w.want()
}

func TestNothingToTell(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	saves := w.saves
	w.until(31, 23)
	w.want()
	if w.saves != saves+1 {
		t.Errorf("saved %d times in a day, want once", w.saves-saves)
	}
}

func TestMissedWhileStopped(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	w.finish(job.Done, "a")
	w.until(31, 8)
	w.now = w.now.Add(5 * time.Hour)
	w.restart()
	w.configure("09:00")
	w.want([]int64{1})
	// The one told late is not told again the next time, nor on a restart.
	w.restart()
	w.configure("09:00")
	w.finish(job.Done, "b")
	w.until(32, 9)
	w.want([]int64{2})
}

func TestTelegramDown(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	w.finish(job.Done, "a")
	w.down = true
	w.until(31, 11)
	w.want()
	w.down = false
	w.finish(job.Done, "b")
	w.until(31, 12)
	w.want([]int64{1, 2})
	w.until(32, 12)
	w.want()
}

func TestSettingsTryAgainAtOnce(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	w.finish(job.Done, "a")
	w.down = true
	w.until(31, 9)
	w.down = false
	w.configure("09:00")
	w.want([]int64{1})
}

func TestTimeChanged(t *testing.T) {
	w := newWorld(t)
	w.configure("20:00")
	w.finish(job.Done, "a")
	// Past already today, so it is for tomorrow, with what is still to tell.
	w.configure("09:00")
	w.until(30, 23)
	w.want()
	w.until(31, 9)
	w.want([]int64{1})
	// Still to come today, so it is for today.
	w.finish(job.Done, "b")
	w.configure("20:00")
	w.until(31, 20)
	w.want([]int64{2})
}

func TestTurnedOffAndOn(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	w.s.Configure(Config{})
	w.until(30, 12)
	w.finish(job.Done, "told as it ended")
	w.configure("09:00")
	w.finish(job.Done, "a")
	w.until(31, 9)
	w.want([]int64{2})
}

func TestOnlyTheLastOfTheSameSubtitles(t *testing.T) {
	w := newWorld(t)
	w.configure("09:00")
	w.finish(job.Failed, "a")
	w.finish(job.Failed, "b")
	w.finish(job.Done, "a")
	w.until(31, 9)
	w.want([]int64{2, 3})
}

func TestOnlyFailures(t *testing.T) {
	w := newWorld(t)
	w.s.Configure(Config{Sender: w, At: "09:00", OnlyFailures: true})
	w.s.look(context.Background())
	w.finish(job.Failed, "run again")
	w.finish(job.Done, "run again")
	w.until(31, 9)
	w.want()
	w.finish(job.Done, "a")
	w.finish(job.Failed, "b")
	w.until(32, 9)
	w.want([]int64{4})
}

func TestNext(t *testing.T) {
	lisbon, err := time.LoadLocation("Europe/Lisbon")
	if err != nil {
		t.Skip(err)
	}
	const layout = "2006-01-02 15:04"
	for _, tt := range []struct{ after, at, want string }{
		{"2026-12-30 08:59", "09:00", "2026-12-30 09:00"},
		{"2026-12-30 09:00", "09:00", "2026-12-31 09:00"},
		{"2026-12-31 09:01", "09:00", "2027-01-01 09:00"},
		// The clocks change: a day of 23 hours, and one of 25.
		{"2026-03-28 09:00", "09:00", "2026-03-29 09:00"},
		{"2026-10-24 09:00", "09:00", "2026-10-25 09:00"},
	} {
		after, err := time.ParseInLocation(layout, tt.after, lisbon)
		if err != nil {
			t.Fatal(err)
		}
		if got := next(after, tt.at).Format(layout); got != tt.want {
			t.Errorf("next(%s, %s) = %s, want %s", tt.after, tt.at, got, tt.want)
		}
	}
}
