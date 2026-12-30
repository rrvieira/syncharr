package job

import "testing"

func TestEpisodeOf(t *testing.T) {
	for name, want := range map[string]Episode{
		"Fargo (2014) - S05E02 - Trials and Tribulations [WEBDL-2160p]-GROUP.mkv": {"Fargo (2014)", 5, 2, 2},
		"Some Anime (2026) - S01E13 - 013 - Title [WEBDL-1080p].mkv":              {"Some Anime (2026)", 1, 13, 13},
		"Two in One (2026) - S01E01-E02 - Pilot [WEBDL-1080p].mkv":                {"Two in One (2026)", 1, 1, 2},
		"Three in One (2026) - S01E01E02E03 - Pilot.mkv":                          {"Three in One (2026)", 1, 1, 3},
		"Short Range (2026) - S01E04-06 - Pilot.mkv":                              {"Short Range (2026)", 1, 4, 6},
		"some.series.s02e03-1080p-GROUP.mkv":                                      {"some.series", 2, 3, 3},
	} {
		if got, ok := EpisodeOf("/media/tv/" + name); !ok || got != want {
			t.Errorf("EpisodeOf(%q) = %+v, %t, want %+v", name, got, ok, want)
		}
	}
	for _, name := range []string{
		"Night Shift (2026) {imdb-tt0000001} [Bluray-1080p]-GROUP.mkv",
		"Daily Show (2026) - 2026-12-30 - Guest [WEBDL-1080p].mkv",
		"S01E01.mkv",
	} {
		if got, ok := EpisodeOf("/media/movies/" + name); ok {
			t.Errorf("EpisodeOf(%q) = %+v, want none", name, got)
		}
	}
}
