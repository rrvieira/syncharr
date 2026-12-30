package telegram

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/rrvieira/syncharr/internal/job"
)

const (
	// maxLines bounds how many lines of a summary tell about syncs, for it to
	// be read at a glance: the page has them all.
	maxLines = 20
	// maxSummary bounds the characters of those lines, tags included, to stay
	// below Telegram's limit of 4096 with the rest.
	maxSummary = 3500
)

// Summarize tells how the finished jobs went, in one message without a
// sound: first those that failed, then the others, in a line for each movie,
// and for the episodes of a series.
func (c *Client) Summarize(ctx context.Context, jobs []job.Job) error {
	var failed, synced []job.Job
	for _, j := range jobs {
		if j.Status == job.Failed {
			failed = append(failed, j)
		} else {
			synced = append(synced, j)
		}
	}
	var counts []string
	if n := len(synced); n > 0 {
		counts = append(counts, fmt.Sprintf("%d synced", n))
	}
	if n := len(failed); n > 0 {
		counts = append(counts, fmt.Sprintf("%d failed", n))
	}

	var b strings.Builder
	b.WriteString("📝 <b>syncharr</b>: " + strings.Join(counts, ", ") + "\n")
	size, more := 0, 0
	for i, e := range append(entries(failed), entries(synced)...) {
		line := "\n" + e.line()
		size += utf8.RuneCountInString(line)
		if more > 0 || i >= maxLines || size > maxSummary {
			more += e.jobs
			continue
		}
		b.WriteString(line)
	}
	if more > 0 {
		fmt.Fprintf(&b, "\n+ %d more", more)
	}
	if c.pageURL != "" {
		b.WriteString("\n\n" + link(c.pageURL, "Open syncharr"))
	}
	return c.send(ctx, b.String(), true)
}

// entry is what a line of a summary tells about: the jobs of a movie, or of
// episodes of a series, that went the same way.
type entry struct {
	// name is the title of the movie, or of the series of the episodes.
	name      string
	episodes  []job.Episode
	languages []string
	// failed tells whether they failed, all with the same error.
	failed bool
	err    string
	// inSync tells whether all were in sync already.
	inSync bool
	jobs   int
}

// entries groups jobs, in the order of the first of each.
func entries(jobs []job.Job) []entry {
	// First by video, to know in which languages each is.
	var videos []entry
	for _, j := range jobs {
		e := entry{name: job.Title(j.Video), failed: j.Status == job.Failed, err: j.Error, inSync: !j.Result.Changed(), jobs: 1}
		if ep, ok := job.EpisodeOf(j.Video); ok {
			e.name, e.episodes = ep.Series, []job.Episode{ep}
		}
		if lang := job.LanguageLabel(job.Language(j.Subtitles, j.Video)); lang != "" {
			e.languages = []string{lang}
		}
		videos = merge(videos, e, func(o entry) bool { return slices.Equal(o.episodes, e.episodes) })
	}
	// Then the episodes that are in the same ones.
	var out []entry
	for _, e := range videos {
		out = merge(out, e, func(o entry) bool { return slices.Equal(o.languages, e.languages) })
	}
	return out
}

// merge adds e to the entry of the same name and error that same chooses, or
// as a new one.
func merge(entries []entry, e entry, same func(entry) bool) []entry {
	i := slices.IndexFunc(entries, func(o entry) bool { return o.name == e.name && o.err == e.err && same(o) })
	if i < 0 {
		return append(entries, e)
	}
	o := &entries[i]
	o.episodes = distinct(append(slices.Clone(o.episodes), e.episodes...), func(a, b job.Episode) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.First, b.First), cmp.Compare(a.Last, b.Last))
	})
	o.languages = distinct(append(slices.Clone(o.languages), e.languages...), strings.Compare)
	o.inSync = o.inSync && e.inSync
	o.jobs += e.jobs
	return entries
}

// distinct sorts s, and returns it without what repeats.
func distinct[T comparable](s []T, compare func(a, b T) int) []T {
	slices.SortFunc(s, compare)
	return slices.Compact(s)
}

func (e entry) line() string {
	name := esc(shorten(e.name))
	if len(e.episodes) > 0 {
		name += " " + codes(e.episodes)
	}
	parts := []string{name}
	if len(e.languages) > 0 {
		parts = append(parts, esc(shorten(strings.Join(e.languages, ", "))))
	}
	mark := "✅ "
	switch {
	case e.failed:
		mark = "❌ "
		parts = append(parts, "<i>"+esc(shorten(e.err))+"</i>")
	case e.inSync:
		parts = append(parts, "already in sync")
	}
	return mark + strings.Join(parts, " · ")
}

// codes names episodes in order, those in a row by the first and the last:
// "S01E01–E03, E05, S02E01".
func codes(episodes []job.Episode) string {
	var b strings.Builder
	for i := 0; i < len(episodes); {
		first := episodes[i]
		last := first.Last
		next := i + 1
		for next < len(episodes) && episodes[next].Season == first.Season && episodes[next].First <= last+1 {
			last = max(last, episodes[next].Last)
			next++
		}
		if i > 0 {
			b.WriteString(", ")
		}
		if i == 0 || episodes[i-1].Season != first.Season {
			fmt.Fprintf(&b, "S%02d", first.Season)
		}
		fmt.Fprintf(&b, "E%02d", first.First)
		if last > first.First {
			fmt.Fprintf(&b, "–E%02d", last)
		}
		i = next
	}
	return b.String()
}
