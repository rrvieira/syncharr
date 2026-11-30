package server

import (
	"time"

	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/settings"
)

// The JSON forms of what the API returns. web/src/api.ts mirrors them.

type statusJSON struct {
	// Syncing is the job running, if any.
	Syncing *syncingJSON `json:"syncing,omitempty"`
	Queued  int          `json:"queued"`
	// Notifications tells whether the syncs are told on Telegram.
	Notifications bool          `json:"notifications"`
	FFsubsync     ffsubsyncJSON `json:"ffsubsync"`
}

type syncingJSON struct {
	jobJSON
	// Phase is a ffsubsync.Phase, and Percent how much of the audio was
	// read, or -1.
	Phase   string `json:"phase"`
	Percent int    `json:"percent"`
}

// ffsubsyncJSON has the version of ffsubsync, or why it can't be run, and
// what keeps it from working its best.
type ffsubsyncJSON struct {
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
	Warning string `json:"warning,omitempty"`
}

type listJSON struct {
	Syncs []jobJSON `json:"syncs"`
	// More tells whether older syncs follow: ?before= the last ID lists
	// them.
	More bool `json:"more"`
}

type jobJSON struct {
	ID        int64  `json:"id"`
	Subtitles string `json:"subtitles"`
	Video     string `json:"video"`
	// Title names the video, and Language the subtitles, e.g. "pt-BR.hi",
	// or "" when their name doesn't tell.
	Title      string     `json:"title"`
	Language   string     `json:"language"`
	Status     string     `json:"status"`
	CreatedAt  time.Time  `json:"createdAt"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Attempts   int        `json:"attempts"`
	// Result is set when done, and Error when failed.
	Result *resultJSON `json:"result,omitempty"`
	Error  string      `json:"error,omitempty"`
	// Log is what ffsubsync logged on the last run, only in the reply about
	// a single job.
	Log *string `json:"log,omitempty"`
}

type resultJSON struct {
	Reference string `json:"reference"`
	// OffsetSeconds is how far the subtitles were shifted, later when
	// positive.
	OffsetSeconds float64 `json:"offsetSeconds"`
	Scale         float64 `json:"scale"`
	Score         float64 `json:"score"`
	// Changed is false when the subtitles were in sync already, and left
	// as they were.
	Changed bool `json:"changed"`
}

func toJobJSON(j job.Job) jobJSON {
	r := jobJSON{
		ID:        j.ID,
		Subtitles: j.Subtitles,
		Video:     j.Video,
		Title:     job.Title(j.Video),
		Language:  job.Language(j.Subtitles, j.Video),
		Status:    string(j.Status),
		CreatedAt: j.CreatedAt,
		Attempts:  j.Attempts,
		Error:     j.Error,
	}
	if !j.StartedAt.IsZero() {
		r.StartedAt = &j.StartedAt
	}
	if !j.FinishedAt.IsZero() {
		r.FinishedAt = &j.FinishedAt
	}
	if j.Status == job.Done {
		r.Result = &resultJSON{
			Reference:     string(j.Result.Reference),
			OffsetSeconds: j.Result.Offset.Seconds(),
			Scale:         j.Result.Scale,
			Score:         j.Result.Score,
			Changed:       j.Result.Changed(),
		}
	}
	return r
}

// settingsJSON is the JSON form of the settings. The bot token is left out:
// Secrets tells whether it is set instead.
type settingsJSON struct {
	Settings settings.Settings `json:"settings"`
	Secrets  map[string]bool   `json:"secrets"`
	// Problems tells what keeps the settings from being used, by field.
	Problems settings.Problems `json:"problems"`
}

func settingsToJSON(st settings.Settings) settingsJSON {
	redacted, secrets := st.Redacted()
	problems := settings.Problems{}
	if _, err := st.Config(); err != nil {
		problems, _ = settings.AsProblems(err)
	}
	return settingsJSON{Settings: redacted, Secrets: secrets, Problems: problems}
}
