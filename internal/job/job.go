// Package job holds what syncharr is asked to do: sync subtitles with their
// video. It tells what came of it, and names it for people.
package job

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Status is where a job stands. The strings are stored: they must not
// change.
type Status string

const (
	Queued  Status = "queued"
	Running Status = "running"
	// Done means the subtitles were synced, or found in sync already.
	Done     Status = "done"
	Failed   Status = "failed"
	Canceled Status = "canceled"
)

// Finished reports whether the job will not run again.
func (s Status) Finished() bool {
	return s == Done || s == Failed || s == Canceled
}

// Reference is what the subtitles were synced against. The strings are
// stored: they must not change.
type Reference string

const (
	// EmbeddedSubtitles is a text subtitle stream of the video, which gives
	// the most exact timing.
	EmbeddedSubtitles Reference = "subtitles"
	// Audio is the speech heard in the video's audio.
	Audio Reference = "audio"
)

// Job is a request to sync subtitles with their video.
type Job struct {
	ID int64
	// Subtitles and Video are the paths of the files, as syncharr sees them.
	// The synced subtitles replace those at Subtitles.
	Subtitles string
	Video     string
	Status    Status
	CreatedAt time.Time
	// StartedAt is when the last run started, and FinishedAt when the job
	// finished: zero until then.
	StartedAt  time.Time
	FinishedAt time.Time
	// Attempts counts the runs started. A run is cut short, and the job
	// queued again, when syncharr stops.
	Attempts int
	// Result is what the sync found, when Done.
	Result Result
	// Error tells people why the job failed, when Failed.
	Error string
}

// Result is what a sync found.
type Result struct {
	Reference Reference
	// Offset is how far the subtitles were shifted: later when positive.
	Offset time.Duration
	// Scale is how much the timing of the subtitles was stretched, to make
	// up for a different frame rate: 1 for none.
	Scale float64
	// Score is how well ffsubsync found the subtitles fit: higher is better,
	// but it can't be compared across videos.
	Score float64
}

// Changed reports whether the subtitles had to change: they were in sync
// otherwise.
func (r Result) Changed() bool {
	return r.Offset != 0 || r.Scale != 1
}

// Duration returns how long the last run of j took, or 0 if it didn't
// finish.
func (j Job) Duration() time.Duration {
	if j.StartedAt.IsZero() || j.FinishedAt.Before(j.StartedAt) {
		return 0
	}
	return j.FinishedAt.Sub(j.StartedAt)
}

// Title names the video for people: its file name, up to the first tag in
// braces or brackets that Radarr and Sonarr add, e.g. "Movie (2026)" for
// "Movie (2026) {imdb-tt1234567} [Bluray-1080p]-GROUP.mkv".
func Title(video string) string {
	name := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	if i := strings.IndexAny(name, "[{"); i > 0 {
		if title := strings.TrimSpace(name[:i]); title != "" {
			return title
		}
	}
	return name
}

// Language returns the tags that the name of subtitles adds to the name of
// their video, as Bazarr names them: "pt-BR.hi" for "Movie.pt-BR.hi.srt"
// next to "Movie.mkv". It returns "" for subtitles named otherwise.
func Language(subtitles, video string) string {
	sub := filepath.Base(subtitles)
	sub = strings.TrimSuffix(sub, filepath.Ext(sub))
	vid := filepath.Base(video)
	vid = strings.TrimSuffix(vid, filepath.Ext(vid))
	tags, ok := strings.CutPrefix(sub, vid+".")
	if !ok {
		return ""
	}
	return tags
}

// flags are what Bazarr tags subtitles with, besides their language.
var flags = map[string]string{"hi": "HI", "cc": "CC", "sdh": "SDH", "forced": "forced"}

// LanguageLabel writes the tags Language returns for people: "pt-BR HI"
// for "pt-BR.hi".
func LanguageLabel(tags string) string {
	parts := strings.Split(tags, ".")
	for i, p := range parts {
		if f, ok := flags[strings.ToLower(p)]; ok && i > 0 {
			parts[i] = f
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// SubtitleFormats are the extensions of the subtitle files ffsubsync reads.
var SubtitleFormats = []string{".srt", ".ass", ".ssa", ".sub", ".vtt"}

// IsSubtitles reports whether path names a subtitle file ffsubsync reads.
func IsSubtitles(path string) bool {
	return slices.Contains(SubtitleFormats, strings.ToLower(filepath.Ext(path)))
}

// Problems tells what is wrong with a request, by field. The messages are
// shown to people as they are.
type Problems map[string]string

func (p Problems) Error() string {
	var b strings.Builder
	b.WriteString("invalid request")
	for i, field := range slices.Sorted(maps.Keys(p)) {
		sep := "; "
		if i == 0 {
			sep = ": "
		}
		fmt.Fprintf(&b, "%s%s: %s", sep, field, p[field])
	}
	return b.String()
}
