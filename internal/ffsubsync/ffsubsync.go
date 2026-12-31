// Package ffsubsync runs ffsubsync (github.com/smacke/ffsubsync), which
// syncs subtitles with their video, and reads what it reports.
//
// ffsubsync exits with 0 in most failures, and even writes garbage then: an
// empty subtitle file, or subtitles shifted at random when the video has no
// speech to sync against. Its log tells, so Sync reads it to decide whether
// the result can be used.
package ffsubsync

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

const (
	// columns is the width ffsubsync's log, which rich lays out for a
	// terminal of that width, is written for: wide enough that messages,
	// which hold long paths, never wrap.
	columns = 2000
	// maxLine bounds how much of a line is read.
	maxLine = 64 << 10
	// waitDelay bounds how long to wait for ffsubsync and the ffmpeg it runs
	// to go once killed.
	waitDelay = 10 * time.Second
)

// ErrNotInstalled is returned when ffsubsync is not found.
var ErrNotInstalled = errors.New("ffsubsync is not installed")

// Runner runs ffsubsync.
type Runner struct {
	// Path is the ffsubsync executable, looked up in PATH unless it has a
	// slash.
	Path string
	// Probe is the ffprobe executable, which comes with the ffmpeg that
	// ffsubsync runs, looked up as Path is. Without one, ffsubsync syncs
	// against any subtitles in text that a video has.
	Probe string
}

// Request is what to sync.
type Request struct {
	Video     string
	Subtitles string
	// Output is where to write the synced subtitles. Its extension sets
	// their format, which ffsubsync keeps as it is.
	Output string
	// MaxOffset is how far, at most, the subtitles may be shifted.
	MaxOffset time.Duration
}

// Phase is the step a sync is at.
type Phase string

const (
	Starting Phase = "starting"
	// ReadingSubtitles is reading the text subtitle streams of the video,
	// which ffsubsync syncs against when there are any with all its lines.
	ReadingSubtitles Phase = "subtitles"
	// ReadingAudio is finding the speech in the video's audio.
	ReadingAudio Phase = "audio"
	Aligning     Phase = "aligning"
)

// Progress tells how far a sync got.
type Progress struct {
	Phase Phase
	// Percent is how much of the audio was read while ReadingAudio, and -1
	// otherwise.
	Percent int
}

// Version returns the version of ffsubsync, e.g. "0.5.1".
func (r Runner) Version(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, r.Path, "--version").Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return "", ErrNotInstalled
		}
		return "", fmt.Errorf("ffsubsync --version: %w", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", errors.New("ffsubsync --version: no version")
	}
	return fields[len(fields)-1], nil
}

// Sync syncs the subtitles of req with its video, writing them to
// req.Output, and calls progress, unless nil, as ffsubsync goes. It returns
// what ffsubsync logged in either case. It fails when ffsubsync does, and
// when what it reports shows that the subtitles it wrote must not be used,
// with an error whose message is for people.
//
// When ctx is done, ffsubsync is killed, with the processes it started, and
// Sync returns ctx.Err().
func (r Runner) Sync(ctx context.Context, req Request, progress func(Progress)) (job.Result, string, error) {
	if progress == nil {
		progress = func(Progress) {}
	}
	rep := newReport(progress)
	args := []string{
		req.Video,
		"-i", req.Subtitles,
		"-o", req.Output,
		"--max-offset-seconds", strconv.Itoa(int(req.MaxOffset / time.Second)),
	}
	if r.Probe != "" {
		partial, err := r.onlyPartial(ctx, req.Video)
		switch {
		case ctx.Err() != nil:
			return job.Result{}, "", ctx.Err()
		case err != nil:
			// ffsubsync reads the video too, and tells better what is wrong.
			rep.log.add("the video's subtitles can't be listed: " + err.Error())
		case partial:
			rep.log.add("the video's only subtitles in text are forced ones, or a few lines: syncing against its audio")
			// ffsubsync's default, but for looking for subtitles first.
			args = append(args, "--vad", "webrtc")
			rep.setPhase(ReadingAudio, -1)
		}
	}
	cmd := exec.CommandContext(ctx, r.Path, args...)
	cmd.Env = append(os.Environ(), "COLUMNS="+strconv.Itoa(columns), "PYTHONUNBUFFERED=1")
	// ffsubsync runs ffmpeg: in a process group of their own, both are
	// killed when ctx is done.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = waitDelay
	out, err := cmd.StdoutPipe()
	if err != nil {
		return job.Result{}, "", err
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return job.Result{}, "", ErrNotInstalled
		}
		return job.Result{}, "", fmt.Errorf("starting ffsubsync: %w", err)
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	sc.Split(scanLines)
	for sc.Scan() {
		rep.line(sc.Text())
	}
	// Reading stops at the end of the output, or else on an error that
	// leaves nothing more to do than wait.
	_, _ = io.Copy(io.Discard, out)
	waitErr := cmd.Wait()
	log := rep.log.String()

	if ctx.Err() != nil {
		return job.Result{}, log, ctx.Err()
	}
	if waitErr != nil {
		if _, ok := errors.AsType[*exec.ExitError](waitErr); !ok {
			return job.Result{}, log, fmt.Errorf("running ffsubsync: %w", waitErr)
		}
		return job.Result{}, log, rep.failure(waitErr)
	}
	res, err := rep.result()
	if err != nil {
		return job.Result{}, log, err
	}
	// Subtitles that ffsubsync can't read come out empty.
	if info, err := os.Stat(req.Output); err != nil || info.Size() == 0 {
		return job.Result{}, log, errors.New("no subtitles could be read from the file")
	}
	return res, log, nil
}

// scanLines splits ffsubsync's output into lines, ending at \n or at \r,
// which tqdm's progress bars end with. A line longer than maxLine is cut.
func scanLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if len(data) >= maxLine {
		return len(data), data, nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
