package ffsubsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rrvieira/syncharr/internal/ffsubsync/ffsubsynctest"
	"github.com/rrvieira/syncharr/internal/job"
)

func TestMain(m *testing.M) {
	ffsubsynctest.Main()
	os.Exit(m.Run())
}

// fake returns a Runner of the fake ffsubsync.
func fake(t *testing.T) Runner {
	t.Setenv(ffsubsynctest.Env())
	return Runner{Path: os.Args[0], Probe: os.Args[0]}
}

// media writes subtitles and a video playing scenario to a temp dir, and
// returns the request syncing them.
func media(t *testing.T, scenario string) Request {
	dir := t.TempDir()
	req := Request{
		Video:     filepath.Join(dir, "Night Shift (2026) ["+scenario+"].mkv"),
		Subtitles: filepath.Join(dir, "Night Shift (2026) ["+scenario+"].pt.srt"),
		Output:    filepath.Join(dir, ".syncharr-1.Night Shift (2026).pt.srt"),
		MaxOffset: time.Minute,
	}
	for _, name := range []string{req.Video, req.Subtitles} {
		if err := os.WriteFile(name, []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return req
}

func TestSync(t *testing.T) {
	r := fake(t)
	tests := []struct {
		scenario string
		want     job.Result
		wantErr  string
	}{
		{ffsubsynctest.Embedded, job.Result{Reference: job.EmbeddedSubtitles, Offset: -3160 * time.Millisecond, Scale: 1, Score: 7226}, ""},
		{ffsubsynctest.Audio, job.Result{Reference: job.Audio, Offset: -3140 * time.Millisecond, Scale: 0.999, Score: 6648}, ""},
		{ffsubsynctest.InSync, job.Result{Reference: job.EmbeddedSubtitles, Offset: 0, Scale: 1, Score: 7250}, ""},
		{ffsubsynctest.Forced, job.Result{Reference: job.Audio, Offset: -3170 * time.Millisecond, Scale: 1, Score: 29753}, ""},
		{ffsubsynctest.NoSpeech, job.Result{}, "no speech was found in the video's audio"},
		{ffsubsynctest.NoAudio, job.Result{}, "ffsubsync failed: Unable to detect speech. Perhaps try specifying a different stream / track, or a different vad."},
		{ffsubsynctest.Empty, job.Result{}, "no subtitles could be read from the file"},
	}
	for _, tt := range tests {
		t.Run(tt.scenario, func(t *testing.T) {
			req := media(t, tt.scenario)
			var phases []Phase
			got, log, err := r.Sync(context.Background(), req, func(p Progress) {
				if len(phases) == 0 || phases[len(phases)-1] != p.Phase {
					phases = append(phases, p.Phase)
				}
			})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Sync() error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Sync() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("Sync() = %+v, want %+v", got, tt.want)
			}
			if got, want := strings.Contains(log, "syncing against its audio"), tt.scenario == ffsubsynctest.Forced; got != want {
				t.Errorf("log tells the video's subtitles were left out: %t, want %t:\n%s", got, want, log)
			}
			if !strings.Contains(log, "extracting speech segments from reference") {
				t.Errorf("log lacks the first message:\n%s", log)
			}
			if richSource.MatchString(log) {
				t.Errorf("log keeps rich's layout:\n%s", log)
			}
			if phases[0] != Starting || (tt.wantErr == "" && phases[len(phases)-1] != Aligning) {
				t.Errorf("phases = %v", phases)
			}
		})
	}
}

// richSource matches the source of a message, which rich writes at the end
// of a line.
var richSource = regexp.MustCompile(`(?m)\.py:\d+$`)

func TestAllPartial(t *testing.T) {
	const (
		forced     = `{"codec_name": "subrip", "disposition": {"forced": 1}, "tags": {"language": "eng"}}`
		titled     = `{"codec_name": "subrip", "disposition": {"forced": 0}, "tags": {"title": "Forced SRT"}}`
		few        = `{"codec_name": "ass", "disposition": {"forced": 0}, "tags": {"title": "Signs", "NUMBER_OF_FRAMES": "7"}}`
		fewOld     = `{"codec_name": "subrip", "disposition": {"forced": 0}, "tags": {"NUMBER_OF_FRAMES-eng": "7"}}`
		fewMP4     = `{"codec_name": "mov_text", "nb_frames": "9", "disposition": {"forced": 0}}`
		whole      = `{"codec_name": "subrip", "disposition": {"forced": 0}, "tags": {"NUMBER_OF_FRAMES": "1632"}}`
		uncounted  = `{"codec_name": "subrip", "disposition": {"forced": 0}, "tags": {"language": "eng"}}`
		inPictures = `{"codec_name": "hdmv_pgs_subtitle", "disposition": {"forced": 0}, "tags": {"NUMBER_OF_FRAMES": "2678"}}`
	)
	tests := []struct {
		name    string
		streams []string
		want    bool
	}{
		{"none", nil, false},
		{"pictures only", []string{inPictures}, false},
		{"forced", []string{forced}, true},
		{"forced by its title", []string{titled}, true},
		{"a few lines", []string{few}, true},
		{"a few lines, by an older mkvmerge", []string{fewOld}, true},
		{"a few lines, in an MP4", []string{fewMP4}, true},
		{"forced, and the whole in pictures", []string{forced, inPictures}, true},
		{"several, all partial", []string{forced, few}, true},
		{"forced and whole", []string{forced, whole}, false},
		{"whole", []string{whole}, false},
		{"not known how many lines", []string{uncounted}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := allPartial([]byte(`{"streams": [` + strings.Join(tt.streams, ",") + `]}`))
			if err != nil || got != tt.want {
				t.Errorf("allPartial() = %t, %v, want %t", got, err, tt.want)
			}
		})
	}
	if _, err := allPartial([]byte("not JSON")); err == nil {
		t.Error("allPartial() takes what isn't JSON")
	}
}

func TestSyncFollowsTheAudio(t *testing.T) {
	r := fake(t)
	var percents []int
	_, _, err := r.Sync(context.Background(), media(t, ffsubsynctest.Audio), func(p Progress) {
		if p.Phase == ReadingAudio {
			percents = append(percents, p.Percent)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(percents) < 3 || percents[0] != -1 || percents[len(percents)-1] != 100 {
		t.Errorf("percents while reading the audio = %v, want -1, then up to 100", percents)
	}
}

func TestSyncKilledWhenCanceled(t *testing.T) {
	r := fake(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	go func() {
		<-started
		cancel()
	}()
	start := time.Now()
	_, log, err := r.Sync(ctx, media(t, ffsubsynctest.Slow), func(p Progress) {
		if p.Phase == ReadingSubtitles {
			close(started)
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Sync() error = %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Sync() returned after %s, want it killed right away", d)
	}
	if !strings.Contains(log, "Checking video for subtitles stream...") {
		t.Errorf("log = %q, want what was written before", log)
	}
}

func TestSyncNotInstalled(t *testing.T) {
	for _, path := range []string{filepath.Join(t.TempDir(), "ffsubsync"), "syncharr-no-such-ffsubsync"} {
		r := Runner{Path: path}
		if _, _, err := r.Sync(context.Background(), media(t, "x"), nil); !errors.Is(err, ErrNotInstalled) {
			t.Errorf("Sync() with %s error = %v, want ErrNotInstalled", path, err)
		}
		if _, err := r.Version(context.Background()); !errors.Is(err, ErrNotInstalled) {
			t.Errorf("Version() with %s error = %v, want ErrNotInstalled", path, err)
		}
	}
}

func TestVersion(t *testing.T) {
	v, err := fake(t).Version(context.Background())
	if err != nil || v != "0.5.1" {
		t.Errorf("Version() = %q, %v, want 0.5.1", v, err)
	}
}

// TestReport reads the logs of the real ffsubsync directly.
func TestReport(t *testing.T) {
	tests := []struct {
		log      string
		wantErr  string
		embedded bool
	}{
		{"embedded", "", true},
		{"audio", "", false},
		{"in-sync", "", true},
		{"no-speech", "no speech", false},
		// The output is empty: Sync tells, from the file.
		{"empty", "", true},
		{"garbage", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.log, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", tt.log+".log"))
			if err != nil {
				t.Fatal(err)
			}
			rep := newReport(func(Progress) {})
			for line := range strings.Lines(strings.ReplaceAll(string(data), "\r", "\n")) {
				rep.line(strings.TrimSuffix(line, "\n"))
			}
			res, err := rep.result()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("result() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("result() error = %v", err)
			}
			if got := res.Reference == job.EmbeddedSubtitles; got != tt.embedded {
				t.Errorf("Reference = %s, want embedded %t", res.Reference, tt.embedded)
			}
		})
	}
}

func TestReportGarbageWarning(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "garbage.log"))
	if err != nil {
		t.Fatal(err)
	}
	rep := newReport(func(Progress) {})
	for line := range strings.Lines(string(data)) {
		rep.line(strings.TrimSuffix(line, "\n"))
	}
	if log := rep.log.String(); !strings.Contains(log, "\nWARNING Skipped unparseable SRT data: ") {
		t.Errorf("log lacks the warning, with its level:\n%s", log)
	}
}

func TestLogBuffer(t *testing.T) {
	var b logBuffer
	line := strings.Repeat("x", 1000)
	for range 200 {
		b.add(line)
	}
	b.add("the end")
	s := b.String()
	if len(s) > maxLog+100 {
		t.Errorf("log of %d bytes, want at most about %d", len(s), maxLog)
	}
	if !strings.Contains(s, "lines left out") || !strings.HasSuffix(s, "the end\n") || !strings.HasPrefix(s, line) {
		t.Errorf("log keeps neither its start, its end, nor tells what it left out: %.80q…%q", s, s[len(s)-40:])
	}
}

func TestScanLines(t *testing.T) {
	data := []byte("a\r\nb\rc\nlast")
	var got []string
	for len(data) > 0 {
		n, tok, err := scanLines(data, true)
		if err != nil || n == 0 {
			t.Fatalf("scanLines() = %d, %q, %v", n, tok, err)
		}
		got = append(got, string(tok))
		data = data[n:]
	}
	if want := []string{"a", "", "b", "c", "last"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("lines = %q, want %q", got, want)
	}
}
