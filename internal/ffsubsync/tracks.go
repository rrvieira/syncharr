package ffsubsync

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// fewLines is how many lines, at least, the subtitles of a whole video have:
// even a short episode has more.
const fewLines = 50

// pictures are the codecs of subtitles that are pictures, not text, which
// ffsubsync leaves out by itself.
var pictures = map[string]bool{
	"hdmv_pgs_subtitle": true,
	"dvd_subtitle":      true,
	"dvb_subtitle":      true,
	"dvb_teletext":      true,
	"xsub":              true,
}

// track is a subtitle stream of a video, as ffprobe tells it.
type track struct {
	Codec       string `json:"codec_name"`
	Frames      string `json:"nb_frames"` // in an MP4
	Disposition struct {
		Forced int `json:"forced"`
	} `json:"disposition"`
	Tags map[string]string `json:"tags"`
}

// partial tells whether the track holds only some of the video's lines, such
// as those in another language than the audio's.
func (t track) partial() bool {
	if t.Disposition.Forced != 0 || strings.Contains(strings.ToLower(t.Tags["title"]), "forced") {
		return true
	}
	n, ok := t.lines()
	return ok && n < fewLines
}

// lines returns how many lines the track has, when the video tells.
func (t track) lines() (int, bool) {
	if n, err := strconv.Atoi(t.Frames); err == nil {
		return n, true
	}
	for name, value := range t.Tags {
		// mkvmerge's statistics, whose names older versions end with a
		// language: NUMBER_OF_FRAMES-eng.
		if strings.HasPrefix(name, "NUMBER_OF_FRAMES") {
			if n, err := strconv.Atoi(value); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// onlyPartial tells whether all the subtitles in text of a video are partial.
// ffsubsync would sync against them, whichever ends last, and nothing fits a
// handful of lines: good subtitles would fail as if they were for another cut.
func (r Runner) onlyPartial(ctx context.Context, video string) (bool, error) {
	out, err := exec.CommandContext(ctx, r.Probe,
		"-v", "error",
		"-select_streams", "s",
		"-show_entries", "stream=codec_name,nb_frames:stream_disposition=forced:stream_tags",
		"-of", "json",
		video,
	).Output()
	if err != nil {
		return false, fmt.Errorf("ffprobe: %w", err)
	}
	return allPartial(out)
}

// allPartial is onlyPartial, from what ffprobe tells.
func allPartial(out []byte) (bool, error) {
	var probed struct {
		Streams []track `json:"streams"`
	}
	if err := json.Unmarshal(out, &probed); err != nil {
		return false, fmt.Errorf("ffprobe: %w", err)
	}
	found := false
	for _, t := range probed.Streams {
		if pictures[t.Codec] {
			continue
		}
		if !t.partial() {
			return false, nil
		}
		found = true
	}
	return found, nil
}
