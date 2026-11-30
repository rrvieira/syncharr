package job

import (
	"testing"
	"time"
)

func TestTitle(t *testing.T) {
	tests := map[string]string{
		"/media/movies/Toy Story 5 (2026) {imdb-tt29355505}/Toy Story 5 (2026) {imdb-tt29355505} [Bluray-2160p][DV HDR10][TrueHD Atmos 7.1][x265]-TRUNKS.mkv":                             "Toy Story 5 (2026)",
		"/media/tv/Silo (2023) {imdb-tt14688458}/Season 03/Silo (2023) - S03E04 - Whatever You Do Dont Go Home [ATVP WEBDL-2160p Proper][DV HDR10Plus][EAC3 Atmos 5.1][h265]-playWEB.mkv": "Silo (2023) - S03E04 - Whatever You Do Dont Go Home",
		"/media/movies/x/No Other Choice (2025) {imdb-tt1527793} {edition-Extended Cut} [Bluray-2160p]-hallowed.mkv":                                                                      "No Other Choice (2025)",
		"/downloads/The.100.S07E11.720p.HDTV.x264-SVA.mkv": "The.100.S07E11.720p.HDTV.x264-SVA",
		"/downloads/[Group] Show - 01.mkv":                 "[Group] Show - 01",
	}
	for video, want := range tests {
		if got := Title(video); got != want {
			t.Errorf("Title(%q) = %q, want %q", video, got, want)
		}
	}
}

func TestLanguage(t *testing.T) {
	const video = "/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.mkv"
	tests := []struct {
		subtitles, tags, label string
	}{
		{"/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.pt-BR.hi.srt", "pt-BR.hi", "pt-BR HI"},
		{"/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.pt.srt", "pt", "pt"},
		{"/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.en.forced.ass", "en.forced", "en forced"},
		{"/media/movies/M (2026)/Subs/English.srt", "", ""},
	}
	for _, tt := range tests {
		tags := Language(tt.subtitles, video)
		if tags != tt.tags {
			t.Errorf("Language(%q) = %q, want %q", tt.subtitles, tags, tt.tags)
		}
		if label := LanguageLabel(tags); label != tt.label {
			t.Errorf("LanguageLabel(%q) = %q, want %q", tags, label, tt.label)
		}
	}
}

func TestIsSubtitles(t *testing.T) {
	for path, want := range map[string]bool{"a.srt": true, "a.SRT": true, "a.ass": true, "a.vtt": true, "a.mkv": false, "srt": false, "/data/syncharr.db": false} {
		if got := IsSubtitles(path); got != want {
			t.Errorf("IsSubtitles(%q) = %t, want %t", path, got, want)
		}
	}
}

func TestResultChanged(t *testing.T) {
	if (Result{Scale: 1}).Changed() {
		t.Error("no shift and no stretch is a change")
	}
	if !(Result{Offset: time.Millisecond, Scale: 1}).Changed() || !(Result{Scale: 1.001}).Changed() {
		t.Error("a shift or a stretch is no change")
	}
}

func TestDuration(t *testing.T) {
	start := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	if d := (Job{StartedAt: start, FinishedAt: start.Add(38 * time.Second)}).Duration(); d != 38*time.Second {
		t.Errorf("Duration() = %s", d)
	}
	if d := (Job{StartedAt: start}).Duration(); d != 0 {
		t.Errorf("Duration() of a job not finished = %s", d)
	}
}
