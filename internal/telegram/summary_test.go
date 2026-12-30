package telegram

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rrvieira/syncharr/internal/job"
)

// finished returns a job of the subtitles in lang of the video of that name:
// failed with err, unless empty, or else shifted by offset.
func finished(name, lang, err string, offset time.Duration) job.Job {
	j := job.Job{
		Video:     "/media/" + name + " [Bluray-1080p]-GROUP.mkv",
		Subtitles: "/media/" + name + " [Bluray-1080p]-GROUP." + lang + ".srt",
		Status:    job.Done,
		Result:    job.Result{Offset: offset, Scale: 1},
	}
	if err != "" {
		j.Status, j.Error, j.Result = job.Failed, err, job.Result{Scale: 1}
	}
	return j
}

func summarize(t *testing.T, pageURL string, jobs []job.Job) string {
	t.Helper()
	api := &fakeAPI{}
	if err := newClient(t, api, 0, pageURL).Summarize(context.Background(), jobs); err != nil {
		t.Fatal(err)
	}
	if len(api.sent) != 1 || api.sent[0]["disable_notification"] != true {
		t.Fatalf("sent %v, want a silent message", api.sent)
	}
	return api.sent[0]["text"].(string)
}

func TestSummarize(t *testing.T) {
	const noFit = "No timing fits these subtitles: they may be for <another> cut"
	got := summarize(t, "http://nas:6766", []job.Job{
		finished("Fargo (2014) - S05E02 - Trials", "pt", "", time.Second),
		finished("Fargo (2014) - S05E01 - Tragedy", "pt", "", 0),
		finished("Fargo (2014) - S05E03 - Paradox", "pt", "", 0),
		finished("Fargo (2014) - S05E05 - Tiger", "pt", "", 0),
		finished("Fargo (2014) - S06E01 - Another", "pt", "", 0),
		finished("Fargo (2014) - S05E04 - Insolubilia", "pt", "", 0),
		finished("Fargo (2014) - S05E04 - Insolubilia", "en", "", 0),
		finished("Tom & Jerry (2021)", "pt-BR.hi", "", 0),
		finished("Tom & Jerry (2021)", "pt", "", 0),
		finished("Oh Hi! (2025)", "pt-BR", noFit, 0),
		finished("Lightyear (2022)", "pt-BR", "", time.Second),
		finished("Lightyear (2022)", "pt", "", 0),
	})
	want := "📝 <b>syncharr</b>: 11 synced, 1 failed\n\n" +
		"❌ Oh Hi! (2025) · pt-BR · <i>No timing fits these subtitles: they may be for &lt;another&gt; cut</i>\n" +
		"✅ Fargo (2014) S05E01–E03, E05, S06E01 · pt\n" +
		"✅ Fargo (2014) S05E04 · en, pt · already in sync\n" +
		"✅ Tom &amp; Jerry (2021) · pt, pt-BR HI · already in sync\n" +
		"✅ Lightyear (2022) · pt, pt-BR\n\n" +
		`<a href="http://nas:6766">Open syncharr</a>`
	if got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

func TestSummarizeOnlyFailures(t *testing.T) {
	got := summarize(t, "", []job.Job{
		finished("Series (2026) - S01E01 - One", "pt", "It broke", 0),
		finished("Series (2026) - S01E02 - Two", "pt", "It broke", 0),
		finished("Series (2026) - S01E03 - Three", "pt", "It broke otherwise", 0),
	})
	want := "📝 <b>syncharr</b>: 3 failed\n\n" +
		"❌ Series (2026) S01E01–E02 · pt · <i>It broke</i>\n" +
		"❌ Series (2026) S01E03 · pt · <i>It broke otherwise</i>"
	if got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

func TestSummarizeMany(t *testing.T) {
	var jobs []job.Job
	for i := range 30 {
		jobs = append(jobs, finished(fmt.Sprintf("Movie %d (2026)", i), "pt", "", 0), finished(fmt.Sprintf("Movie %d (2026)", i), "en", "", 0))
	}
	got := summarize(t, "", jobs)
	if !strings.HasPrefix(got, "📝 <b>syncharr</b>: 60 synced\n") || !strings.HasSuffix(got, "\n✅ Movie 19 (2026) · en, pt · already in sync\n+ 20 more") {
		t.Errorf("text =\n%s", got)
	}

	// However long what is told is, Telegram takes it.
	for i := range jobs {
		jobs[i] = finished(fmt.Sprintf("Movie %d %s", i, strings.Repeat("&", 400)), "pt", strings.Repeat("é", 400), 0)
	}
	if got := summarize(t, "http://nas:6766", jobs); utf8.RuneCountInString(got) > 4096 || !strings.Contains(got, " more\n\n<a ") {
		t.Errorf("text of %d characters =\n%s", utf8.RuneCountInString(got), got)
	}
}
