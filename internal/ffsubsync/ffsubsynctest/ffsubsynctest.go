// Package ffsubsynctest fakes ffsubsync in tests: the test binary, run
// again with Env, plays what the real ffsubsync did in a case recorded in
// internal/ffsubsync/testdata. A test package uses it from its TestMain:
//
//	func TestMain(m *testing.M) {
//		ffsubsynctest.Main()
//		os.Exit(m.Run())
//	}
package ffsubsynctest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const envVar = "SYNCHARR_FAKE_FFSUBSYNC"

// The cases recorded, which a video plays when its file name holds one in
// brackets, e.g. "Movie (2026) [audio].mkv". A video naming none plays
// Embedded.
const (
	// Embedded synced the subtitles against those of the video.
	Embedded = "embedded"
	// Audio synced them against the speech in the audio.
	Audio = "audio"
	// InSync found them in sync.
	InSync = "in-sync"
	// NoSpeech wrote shifted subtitles, though it found no speech.
	NoSpeech = "no-speech"
	// NoAudio failed with a traceback, as the video has no audio.
	NoAudio = "no-audio"
	// Empty wrote an empty file, as the subtitles had no lines.
	Empty = "empty"
	// Slow writes the start of a log, then hangs until killed.
	Slow = "slow"
)

// Synced is what the fake writes before the subtitles it is given, as
// synced subtitles.
const Synced = "synced by the fake ffsubsync\n"

// Env returns the environment variables that make the test binary a fake
// ffsubsync, to set with t.Setenv: the binary is os.Args[0].
func Env() (name, value string) {
	_, file, _, _ := runtime.Caller(0)
	return envVar, filepath.Join(filepath.Dir(file), "..", "testdata")
}

// Main plays ffsubsync and exits, when the test binary is run as a fake.
// It returns otherwise.
func Main() {
	testdata := os.Getenv(envVar)
	if testdata == "" {
		return
	}
	os.Exit(run(testdata, os.Args[1:]))
}

func run(testdata string, args []string) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("ffsubsync 0.5.1")
		return 0
	}
	if len(args) < 5 || args[1] != "-i" || args[3] != "-o" {
		fmt.Fprintf(os.Stderr, "fake ffsubsync: unexpected arguments %q\n", args)
		return 2
	}
	video, subtitles, output := args[0], args[2], args[4]

	scenario := Embedded
	for _, s := range []string{Embedded, Audio, InSync, NoSpeech, NoAudio, Empty, Slow} {
		if strings.Contains(filepath.Base(video), "["+s+"]") {
			scenario = s
		}
	}
	logName := scenario
	if scenario == Slow {
		logName = Audio
	}
	log, err := os.ReadFile(filepath.Join(testdata, logName+".log"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if scenario == Slow {
		lines := strings.SplitAfterN(string(log), "\n", 3)
		fmt.Fprint(os.Stderr, lines[0]+lines[1])
		time.Sleep(time.Minute)
		return 3
	}
	fmt.Fprint(os.Stderr, string(log))

	switch scenario {
	case NoAudio:
		return 1
	case Empty:
		return write(output, nil)
	}
	in, err := os.ReadFile(subtitles)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return write(output, append([]byte(Synced), in...))
}

func write(name string, data []byte) int {
	if err := os.WriteFile(name, data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
