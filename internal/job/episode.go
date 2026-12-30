package job

import (
	"regexp"
	"strconv"
)

// Episode is which episodes of a series a video holds, from First to Last:
// the same one, as a rule.
type Episode struct {
	Series      string
	Season      int
	First, Last int
}

// maxEpisodes bounds how many episodes a video holds: a further number in its
// name is something else, e.g. the 1080 of "S01E01-1080p".
const maxEpisodes = 20

// episode finds the first and last episodes in a title, named as Sonarr does:
// "Series (2026) - S01E02 - Title", or "S01E02-E03" and "S01E02E03" for more
// than one.
var episode = regexp.MustCompile(`^(.+?)[ ._-]+[Ss](\d{1,4})[Ee](\d{1,4})(?:(?:-?[Ee]|-)(\d{1,4}))*`)

// EpisodeOf tells which episodes the video holds, by its name. It reports
// false when it names none, as a movie's.
func EpisodeOf(video string) (Episode, bool) {
	m := episode.FindStringSubmatch(Title(video))
	if m == nil {
		return Episode{}, false
	}
	// The digits are few enough to always be a number, and none is 0.
	season, _ := strconv.Atoi(m[2])
	first, _ := strconv.Atoi(m[3])
	last, _ := strconv.Atoi(m[4])
	if last < first || last-first >= maxEpisodes {
		last = first
	}
	return Episode{Series: m[1], Season: season, First: first, Last: last}, true
}
