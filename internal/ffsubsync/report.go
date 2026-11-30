package ffsubsync

import (
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

// maxLog bounds the log kept of a sync: its first and last lines are kept,
// half of it each.
const maxLog = 64 << 10

var (
	// logLine matches a line of ffsubsync's log as rich writes it: the time,
	// only when it changed, the level, the message, and the source of the
	// message, right-aligned.
	logLine = regexp.MustCompile(`^(?:\[[\d:.]+\])?\s*(DEBUG|INFO|WARNING|ERROR|CRITICAL)\s+(.*?)(?:\s+[\w.-]+\.py:\d+)?$`)
	// progressLine matches tqdm's progress bars, e.g.
	// " 45%|████▌     | 27.0/60.0 [00:01<00:01, 26.1it/s]".
	progressLine = regexp.MustCompile(`^\s*(\d{1,3})%\|`)
	// exceptionLine matches the last line of a Python traceback.
	exceptionLine = regexp.MustCompile(`^(?:[\w.]+\.)?(\w*(?:Error|Exception)): (.+)$`)
)

// report reads ffsubsync's output, line by line: it keeps the log, follows
// the progress and collects what the result depends on.
type report struct {
	progress func(Progress)
	phase    Phase
	percent  int

	log logBuffer

	embedded    bool
	speech      float64
	speechKnown bool
	score       float64
	offset      float64
	scale       float64
	found       int // how many of score, offset and scale were reported
	wrote       bool
	syncFailed  bool
	lowQuality  string
	exception   string
	lastError   string
}

func newReport(progress func(Progress)) *report {
	r := &report{progress: progress, phase: Starting, percent: -1}
	progress(Progress{Phase: Starting, Percent: -1})
	return r
}

func (r *report) setPhase(p Phase, percent int) {
	if p == r.phase && percent == r.percent {
		return
	}
	r.phase, r.percent = p, percent
	r.progress(Progress{Phase: p, Percent: percent})
}

// line reads a line of the output.
func (r *report) line(raw string) {
	line := strings.TrimRight(raw, " \t")
	if strings.TrimSpace(line) == "" {
		return
	}
	if m := progressLine.FindStringSubmatch(line); m != nil {
		percent, _ := strconv.Atoi(m[1])
		r.setPhase(ReadingAudio, min(percent, 100))
		return
	}
	m := logLine.FindStringSubmatch(line)
	if m == nil {
		// A traceback, or a message rich wrapped.
		text := strings.TrimSpace(line)
		if e := exceptionLine.FindStringSubmatch(text); e != nil {
			r.exception = e[2]
		}
		r.log.add(line)
		return
	}
	level, msg := m[1], m[2]
	if level == "INFO" {
		r.log.add(msg)
	} else {
		r.log.add(level + " " + msg)
	}
	if level == "ERROR" || level == "CRITICAL" {
		r.lastError = msg
	}
	r.message(msg)
}

// message takes in what a message of the log tells.
func (r *report) message(msg string) {
	switch {
	case msg == "Checking video for subtitles stream...":
		r.setPhase(ReadingSubtitles, -1)
	case msg == "...success!" && r.phase == ReadingSubtitles:
		r.embedded = true
	case strings.HasPrefix(msg, "detected encoding:"), msg == "...done":
	case r.phase == ReadingSubtitles && !r.embedded:
		// Anything else tells why the subtitle streams can't be used,
		// e.g. "Video file appears to lack subtitle stream".
		r.setPhase(ReadingAudio, -1)
	}

	if v, ok := strings.CutPrefix(msg, "total of speech segments: "); ok {
		r.speech, r.speechKnown = parseFloat(v)
	}
	switch {
	case strings.HasPrefix(msg, "extracting speech segments from subtitles"), msg == "computing alignments...":
		r.setPhase(Aligning, -1)
	case strings.HasPrefix(msg, "score: "):
		r.score = r.number(msg)
	case strings.HasPrefix(msg, "offset seconds: "):
		r.offset = r.number(msg)
	case strings.HasPrefix(msg, "framerate scale factor: "):
		r.scale = r.number(msg)
	case strings.HasPrefix(msg, "writing output to "):
		r.wrote = true
	case strings.HasPrefix(msg, "failed to sync"):
		r.syncFailed = true
	case strings.HasPrefix(msg, "low-quality alignment"):
		r.lowQuality = msg
	}
}

// number returns the number that ends msg, and counts it as found.
func (r *report) number(msg string) float64 {
	v, ok := parseFloat(msg[strings.LastIndexByte(msg, ' ')+1:])
	if ok {
		r.found++
	}
	return v
}

func parseFloat(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// failure returns why ffsubsync exited with an error.
func (r *report) failure(err error) error {
	switch {
	case r.exception != "":
		return fmt.Errorf("ffsubsync failed: %s", r.exception)
	case r.lastError != "":
		return fmt.Errorf("ffsubsync failed: %s", r.lastError)
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() >= 0 {
		return fmt.Errorf("ffsubsync failed with exit status %d", ee.ExitCode())
	}
	return fmt.Errorf("ffsubsync failed: %w", err)
}

// result returns what ffsubsync reported, once it exited with 0, or why it
// can't be used.
func (r *report) result() (job.Result, error) {
	switch {
	case r.syncFailed:
		if r.exception != "" {
			return job.Result{}, fmt.Errorf("ffsubsync failed: %s", r.exception)
		}
		return job.Result{}, errors.New("ffsubsync failed: see its log")
	case r.speechKnown && r.speech == 0:
		return job.Result{}, errors.New("no speech was found in the video's audio, to sync against")
	case r.lowQuality != "":
		return job.Result{}, fmt.Errorf("ffsubsync found no reliable timing: %s", r.lowQuality)
	case !r.wrote || r.found < 3:
		return job.Result{}, errors.New("ffsubsync reported no result: see its log")
	case r.score < 0:
		// ffsubsync's own test of success: the subtitles fit better
		// anywhere than where it would put them.
		return job.Result{}, errors.New("no timing fits these subtitles: they may be for another cut of the video")
	}
	res := job.Result{
		Reference: job.Audio,
		// ffsubsync reports milliseconds.
		Offset: time.Duration(math.Round(r.offset*1000)) * time.Millisecond,
		Scale:  r.scale,
		Score:  r.score,
	}
	if r.embedded {
		res.Reference = job.EmbeddedSubtitles
	}
	return res, nil
}

// logBuffer keeps the first and the last lines of a log, up to maxLog
// bytes, and counts those left out between them.
type logBuffer struct {
	head    strings.Builder
	tail    []string
	tailLen int
	dropped int
}

func (b *logBuffer) add(line string) {
	if b.head.Len()+len(line)+1 <= maxLog/2 && len(b.tail) == 0 {
		b.head.WriteString(line)
		b.head.WriteByte('\n')
		return
	}
	b.tail = append(b.tail, line)
	b.tailLen += len(line) + 1
	for b.tailLen > maxLog/2 && len(b.tail) > 0 {
		b.tailLen -= len(b.tail[0]) + 1
		b.tail = b.tail[1:]
		b.dropped++
	}
}

func (b *logBuffer) String() string {
	var s strings.Builder
	s.WriteString(b.head.String())
	if b.dropped > 0 {
		fmt.Fprintf(&s, "… %d lines left out …\n", b.dropped)
	}
	for _, l := range b.tail {
		s.WriteString(l)
		s.WriteByte('\n')
	}
	return s.String()
}
