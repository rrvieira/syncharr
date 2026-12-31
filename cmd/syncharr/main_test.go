package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rrvieira/syncharr/internal/ffsubsync"
	"github.com/rrvieira/syncharr/internal/ffsubsync/ffsubsynctest"
	"github.com/rrvieira/syncharr/internal/store"
	"github.com/rrvieira/syncharr/internal/summary"
)

func TestMain(m *testing.M) {
	ffsubsynctest.Main()
	os.Exit(m.Run())
}

// fakeTelegram impersonates api.telegram.org, and fails requests to any
// other host.
type fakeTelegram struct {
	t    *testing.T
	mu   sync.Mutex
	sent []map[string]any
}

func (f *fakeTelegram) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.telegram.org" || r.URL.Path != "/botBOT:TOKEN/sendMessage" {
		f.t.Errorf("unexpected request to %s%s", r.URL.Host, r.URL.Path)
		return nil, errors.New("unexpected request")
	}
	var msg map[string]any
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.sent = append(f.sent, msg)
	f.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"ok":true,"result":{}}`)),
		Request:    r,
	}, nil
}

func (f *fakeTelegram) texts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var texts []string
	for _, m := range f.sent {
		texts = append(texts, m["text"].(string))
	}
	return texts
}

// app is a running syncharr.
type app struct {
	t        *testing.T
	url      string
	log      *syncBuffer
	telegram *fakeTelegram
	stop     func()
}

// syncBuffer is a bytes.Buffer safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// start runs syncharr with the given environment.
func start(t *testing.T, env map[string]string) *app {
	t.Setenv(ffsubsynctest.Env())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := &app{t: t, url: "http://" + ln.Addr().String(), log: &syncBuffer{}, telegram: &fakeTelegram{t: t}}
	assets := fstest.MapFS{"index.html": {Data: []byte("<html>syncharr</html>")}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		done <- run(ctx, func(name string) string { return env[name] }, a.log, ln, a.telegram, assets, ffsubsync.Runner{Path: os.Args[0]})
	}()
	var once sync.Once
	a.stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("run() = %v", err)
			}
		})
	}
	t.Cleanup(func() {
		a.stop()
		if testing.Verbose() {
			t.Logf("log:\n%s", a.log)
		}
	})
	return a
}

// call sends a request to syncharr, and decodes its JSON reply into out
// unless nil.
func (a *app) call(method, path, contentType, body string, wantStatus int, out any) {
	a.t.Helper()
	req, err := http.NewRequest(method, a.url+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		a.t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, data, wantStatus)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			a.t.Fatalf("%s %s: %v: %s", method, path, err, data)
		}
	}
}

// bazarr asks for a sync as the post-processing command of the README does:
// curl --data-urlencode of the placeholders.
func (a *app) bazarr(subtitles, video string, wantStatus int) map[string]any {
	a.t.Helper()
	var j map[string]any
	form := url.Values{"subtitles": {subtitles}, "video": {video}}.Encode()
	a.call("POST", "/api/syncs", "application/x-www-form-urlencoded", form, wantStatus, &j)
	return j
}

// wait waits for the sync with the given ID to finish, and returns it.
func (a *app) wait(id float64) map[string]any {
	a.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var j map[string]any
		a.call("GET", fmt.Sprintf("/api/syncs/%d", int(id)), "", "", http.StatusOK, &j)
		switch j["status"] {
		case "done", "failed", "canceled":
			return j
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("sync %d did not finish: %v", int(id), j)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// media writes a movie folder as Radarr and Bazarr leave it: a video
// playing the fake ffsubsync's scenario, and its Portuguese subtitles.
func media(t *testing.T, root, title, scenario string) (subtitles, video string) {
	dir := filepath.Join(root, "movies", title+" {imdb-tt0000001}")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, title+" {imdb-tt0000001} [Bluray-1080p]["+scenario+"]-GROUP")
	video, subtitles = base+".mkv", base+".pt-BR.srt"
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subtitles, []byte("1\n00:00:07,200 --> 00:00:10,419\nBoa noite.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return subtitles, video
}

// legacyEnv is how syncharr 1 ran on the NAS.
func legacyEnv(t *testing.T) map[string]string {
	return map[string]string{
		"DATABASE_PATH":            filepath.Join(t.TempDir(), "syncharr.db"),
		"TELEGRAM_USER_TOKEN":      "BOT:TOKEN",
		"TELEGRAM_CHAT_ID":         "395669",
		"SYNC_WINDOW_SIZE_SETTING": "120",
		"SYNC_TOOLS":               `["smacke/ffsubsync", "sc0ty/subsync"]`,
		"SYNC_VERBOSE_SETTING":     "2",
	}
}

func TestEndToEnd(t *testing.T) {
	root := t.TempDir()
	env := legacyEnv(t)
	a := start(t, env)

	// The settings of syncharr 1 are imported.
	var st struct {
		Settings struct {
			Telegram struct {
				Token  string `json:"token"`
				ChatID string `json:"chatId"`
			} `json:"telegram"`
			MaxOffsetSeconds int `json:"maxOffsetSeconds"`
		} `json:"settings"`
		Secrets map[string]bool `json:"secrets"`
	}
	a.call("GET", "/api/settings", "", "", http.StatusOK, &st)
	if st.Settings.MaxOffsetSeconds != 120 || st.Settings.Telegram.ChatID != "395669" || st.Settings.Telegram.Token != "" || !st.Secrets["telegram.token"] {
		t.Errorf("settings = %+v", st)
	}
	if !strings.Contains(a.log.String(), "SYNC_TOOLS is no longer used") {
		t.Error("no warning about SYNC_TOOLS")
	}

	var status map[string]any
	a.call("GET", "/api/status", "", "", http.StatusOK, &status)
	if status["notifications"] != true || status["ffsubsync"].(map[string]any)["version"] != "0.5.1" {
		t.Errorf("status = %v", status)
	}

	// Bazarr before syncharr 2's command, since its 1.6.2.
	a.bazarr("{{subtitles}}", "{{episode}}", http.StatusUnprocessableEntity)

	subs, video := media(t, root, "Night Shift (2026)", ffsubsynctest.Embedded)
	synced := a.wait(a.bazarr(subs, video, http.StatusCreated)["id"].(float64))
	if synced["status"] != "done" || synced["title"] != "Night Shift (2026)" || synced["language"] != "pt-BR" {
		t.Errorf("sync = %v", synced)
	}
	if !strings.Contains(synced["log"].(string), "offset seconds: -3.160") {
		t.Errorf("log = %q", synced["log"])
	}
	if data, _ := os.ReadFile(subs); !strings.HasPrefix(string(data), ffsubsynctest.Synced) {
		t.Errorf("subtitles = %q, want them synced", data)
	}

	subs, video = media(t, root, "Silent Film (1927)", ffsubsynctest.NoAudio)
	failed := a.wait(a.bazarr(subs, video, http.StatusCreated)["id"].(float64))
	if failed["status"] != "failed" || !strings.HasPrefix(failed["error"].(string), "ffsubsync failed: Unable to detect speech") {
		t.Errorf("sync = %v", failed)
	}

	texts := a.telegram.texts()
	if len(texts) != 2 || !strings.HasPrefix(texts[0], "✅ <b>Synced</b> · pt-BR\nNight Shift (2026)\n3.16 s earlier") ||
		!strings.HasPrefix(texts[1], "❌ <b>Couldn't sync</b> · pt-BR\nSilent Film (1927)\n<i>ffsubsync failed:") {
		t.Errorf("Telegram messages:\n%s", strings.Join(texts, "\n---\n"))
	}

	// Only failures are told from now on.
	var saved map[string]any
	a.call("PUT", "/api/settings", "application/json", `{"telegram":{"chatId":"395669","onlyFailures":true},"maxOffsetSeconds":90}`, http.StatusOK, &saved)
	retried := a.wait(func() float64 {
		var j map[string]any
		a.call("POST", fmt.Sprintf("/api/syncs/%d/retry", int(synced["id"].(float64))), "", "", http.StatusCreated, &j)
		return j["id"].(float64)
	}())
	if retried["status"] != "done" {
		t.Errorf("retried sync = %v", retried)
	}
	if n := len(a.telegram.texts()); n != 2 {
		t.Errorf("%d messages, want no more than 2", n)
	}

	var list struct {
		Syncs []map[string]any `json:"syncs"`
		More  bool             `json:"more"`
	}
	a.call("GET", "/api/syncs?limit=2", "", "", http.StatusOK, &list)
	if len(list.Syncs) != 2 || !list.More || list.Syncs[0]["id"] != retried["id"] {
		t.Errorf("list = %+v", list)
	}
	a.call("GET", "/api/syncs?status=failed", "", "", http.StatusOK, &list)
	if len(list.Syncs) != 1 || list.Syncs[0]["id"] != failed["id"] {
		t.Errorf("failed syncs = %+v", list)
	}

	// On the next start, the settings are those saved, and the variables
	// ignored.
	a.stop()
	b := start(t, env)
	b.call("GET", "/api/settings", "", "", http.StatusOK, &st)
	if st.Settings.MaxOffsetSeconds != 90 {
		t.Errorf("settings after a restart = %+v", st.Settings)
	}
	if !strings.Contains(b.log.String(), "these variables are ignored") {
		t.Error("no warning about the variables ignored")
	}
}

func TestDailySummary(t *testing.T) {
	root := t.TempDir()
	env := legacyEnv(t)
	a := start(t, env)
	subs, video := media(t, root, "Before (2026)", ffsubsynctest.Embedded)
	a.wait(a.bazarr(subs, video, http.StatusCreated)["id"].(float64))

	var problem struct {
		Problems map[string]string `json:"problems"`
	}
	a.call("PUT", "/api/settings", "application/json", `{"telegram":{"dailySummary":true,"summaryTime":""}}`, http.StatusUnprocessableEntity, &problem)
	if problem.Problems["telegram.summaryTime"] == "" {
		t.Errorf("problems = %v", problem.Problems)
	}
	// 12 hours from now, for the test not to run at that time.
	at := time.Now().Add(12 * time.Hour).Format("15:04")
	a.call("PUT", "/api/settings", "application/json", `{"telegram":{"dailySummary":true,"summaryTime":"`+at+`"}}`, http.StatusOK, nil)
	summaryState := func(ready func(summary.State) bool) summary.State {
		t.Helper()
		db, err := store.Open(context.Background(), env["DATABASE_PATH"])
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			st, err := db.Summary(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if ready(st) {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("summary state = %+v", st)
			}
		}
	}
	summaryState(func(st summary.State) bool { return st.At == at })

	// The syncs are no longer told as they end.
	for title, scenario := range map[string]string{"Night Shift (2026)": ffsubsynctest.Embedded, "Silent Film (1927)": ffsubsynctest.NoAudio} {
		subs, video := media(t, root, title, scenario)
		a.wait(a.bazarr(subs, video, http.StatusCreated)["id"].(float64))
	}
	a.stop()
	if texts := a.telegram.texts(); len(texts) != 1 || !strings.Contains(texts[0], "Before (2026)") {
		t.Errorf("Telegram messages:\n%s", strings.Join(texts, "\n---\n"))
	}

	// Its time passed while syncharr was stopped.
	db, err := store.Open(context.Background(), env["DATABASE_PATH"])
	if err != nil {
		t.Fatal(err)
	}
	st, err := db.Summary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st.Since = st.Since.Add(-24 * time.Hour)
	if err := db.SaveSummary(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	b := start(t, env)
	summaryState(func(now summary.State) bool { return now.LastJob > st.LastJob })
	b.stop()
	texts := b.telegram.texts()
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "📝 <b>syncharr</b>: 1 synced, 1 failed\n\n❌ Silent Film (1927) · pt-BR · <i>ffsubsync failed:") ||
		!strings.HasSuffix(texts[0], "</i>\n✅ Night Shift (2026) · pt-BR") {
		t.Errorf("Telegram messages:\n%s", strings.Join(texts, "\n---\n"))
	}
	if len(b.telegram.sent) == 1 && b.telegram.sent[0]["disable_notification"] != true {
		t.Error("the summary makes a sound")
	}
}

func TestFirstStartWithoutSettings(t *testing.T) {
	a := start(t, map[string]string{"DATABASE_PATH": filepath.Join(t.TempDir(), "syncharr.db")})
	var status map[string]any
	a.call("GET", "/api/status", "", "", http.StatusOK, &status)
	if status["notifications"] != false {
		t.Errorf("status = %v", status)
	}
	// Syncs need no settings.
	subs, video := media(t, t.TempDir(), "Night Shift (2026)", ffsubsynctest.Audio)
	if j := a.wait(a.bazarr(subs, video, http.StatusCreated)["id"].(float64)); j["status"] != "done" {
		t.Errorf("sync = %v", j)
	}
	if len(a.telegram.texts()) != 0 {
		t.Error("told about a sync without Telegram set up")
	}
}

func TestStopDuringASync(t *testing.T) {
	env := map[string]string{"DATABASE_PATH": filepath.Join(t.TempDir(), "syncharr.db")}
	root := t.TempDir()
	a := start(t, env)
	subs, video := media(t, root, "Long Movie (2026)", ffsubsynctest.Slow)
	j := a.bazarr(subs, video, http.StatusCreated)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status map[string]any
		a.call("GET", "/api/status", "", "", http.StatusOK, &status)
		if s, ok := status["syncing"].(map[string]any); ok && s["phase"] == "subtitles" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sync did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stopping := time.Now()
	a.stop()
	if d := time.Since(stopping); d > 5*time.Second {
		t.Errorf("stopping took %s", d)
	}

	// It runs again on the next start, and the job can be canceled then.
	b := start(t, env)
	var again map[string]any
	b.call("POST", fmt.Sprintf("/api/syncs/%d/cancel", int(j["id"].(float64))), "", "", http.StatusOK, &again)
	if again["status"] != "canceled" || again["attempts"].(float64) > 2 {
		t.Errorf("sync = %v", again)
	}
}
