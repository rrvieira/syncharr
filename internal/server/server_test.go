package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rrvieira/syncharr/internal/ffsubsync"
	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/queue"
	"github.com/rrvieira/syncharr/internal/settings"
	"github.com/rrvieira/syncharr/internal/store"
)

const (
	subs  = "/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.pt-BR.srt"
	video = "/media/movies/M (2026)/M (2026) [Bluray-1080p]-G.mkv"
)

var created = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// fakeSyncs keeps jobs in memory.
type fakeSyncs struct {
	jobs    map[int64]job.Job
	filter  store.Filter
	running *queue.Running
}

func (f *fakeSyncs) Add(_ context.Context, subtitles, video string) (job.Job, bool, error) {
	if !strings.HasPrefix(subtitles, "/") {
		return job.Job{}, false, job.Problems{"subtitles": "Enter the absolute path of the file, as syncharr sees it"}
	}
	for _, j := range f.jobs {
		if j.Subtitles == subtitles && j.Status == job.Queued {
			return j, false, nil
		}
	}
	j := job.Job{ID: int64(len(f.jobs) + 1), Subtitles: subtitles, Video: video, Status: job.Queued, CreatedAt: created}
	f.jobs[j.ID] = j
	return j, true, nil
}

func (f *fakeSyncs) Retry(ctx context.Context, id int64) (job.Job, bool, error) {
	j, ok := f.jobs[id]
	switch {
	case !ok:
		return job.Job{}, false, queue.ErrNotFound
	case !j.Status.Finished():
		return job.Job{}, false, queue.ErrNotFinished
	}
	return f.Add(ctx, j.Subtitles, j.Video)
}

func (f *fakeSyncs) Cancel(_ context.Context, id int64) (job.Job, error) {
	j, ok := f.jobs[id]
	switch {
	case !ok:
		return job.Job{}, queue.ErrNotFound
	case j.Status.Finished():
		return j, queue.ErrFinished
	}
	j.Status = job.Canceled
	f.jobs[id] = j
	return j, nil
}

func (f *fakeSyncs) Job(_ context.Context, id int64) (job.Job, string, error) {
	j, ok := f.jobs[id]
	if !ok {
		return job.Job{}, "", queue.ErrNotFound
	}
	return j, "score: 7226.000\n", nil
}

func (f *fakeSyncs) Jobs(_ context.Context, filter store.Filter) ([]job.Job, bool, error) {
	f.filter = filter
	var jobs []job.Job
	for id := int64(len(f.jobs)); id > 0; id-- {
		jobs = append(jobs, f.jobs[id])
	}
	return jobs, true, nil
}

func (f *fakeSyncs) Status(context.Context) (queue.Status, error) {
	return queue.Status{Running: f.running, Queued: 1}, nil
}

// fakeSettings keeps the settings in memory.
type fakeSettings struct {
	s      settings.Settings
	tested *settings.Telegram
}

func (f *fakeSettings) Settings() settings.Settings { return f.s }

func (f *fakeSettings) UpdateSettings(_ context.Context, next settings.Settings) (settings.Settings, error) {
	updated, err := f.s.Update(next)
	if err != nil {
		return settings.Settings{}, err
	}
	f.s = updated
	return updated, nil
}

func (f *fakeSettings) TestTelegram(_ context.Context, t settings.Telegram) error {
	f.tested = &t
	return nil
}

type fixture struct {
	t        *testing.T
	handler  http.Handler
	syncs    *fakeSyncs
	settings *fakeSettings
	log      *bytes.Buffer
}

func newFixture(t *testing.T) *fixture {
	syncs := &fakeSyncs{jobs: map[int64]job.Job{
		1: {ID: 1, Subtitles: subs, Video: video, Status: job.Done, CreatedAt: created, StartedAt: created, FinishedAt: created.Add(time.Minute), Attempts: 1,
			Result: job.Result{Reference: job.Audio, Offset: -3160 * time.Millisecond, Scale: 1, Score: 6648}},
		2: {ID: 2, Subtitles: "/media/a.srt", Video: "/media/a.mkv", Status: job.Running, CreatedAt: created, StartedAt: created, Attempts: 1},
	}}
	sets := &fakeSettings{s: settings.Settings{Telegram: settings.Telegram{Token: "secret", ChatID: "1"}, MaxOffsetSeconds: 60}}
	assets := fstest.MapFS{
		"index.html":      {Data: []byte("<html>syncharr</html>")},
		"assets/app-1.js": {Data: []byte("app()")},
		"favicon.svg":     {Data: []byte("<svg/>")},
	}
	var log bytes.Buffer
	h, err := New(Services{Syncs: syncs, Settings: sets, Tool: Tool{Version: "0.5.1"}}, assets, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, handler: h, syncs: syncs, settings: sets, log: &log}
}

// do sends a request, with a body of the given content type unless empty,
// and returns the response and its body decoded into a map.
func (f *fixture) do(method, target, contentType, body string, header ...string) (*http.Response, map[string]any) {
	f.t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	data, _ := io.ReadAll(resp.Body)
	var v map[string]any
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(data, &v); err != nil {
			f.t.Fatalf("%s %s: invalid JSON %q", method, target, data)
		}
	}
	return resp, v
}

func TestAddAsBazarrDoes(t *testing.T) {
	f := newFixture(t)
	form := url.Values{"subtitles": {"/media/b.pt.srt"}, "video": {"/media/b.mkv"}}.Encode()

	resp, body := f.do("POST", "/api/syncs", "application/x-www-form-urlencoded", form)
	if resp.StatusCode != http.StatusCreated || body["status"] != "queued" || body["subtitles"] != "/media/b.pt.srt" {
		t.Fatalf("POST /api/syncs = %d %v", resp.StatusCode, body)
	}
	resp, body = f.do("POST", "/api/syncs", "application/x-www-form-urlencoded", form)
	if resp.StatusCode != http.StatusOK || body["id"] != float64(3) {
		t.Errorf("POST /api/syncs again = %d %v, want the same job", resp.StatusCode, body)
	}
	resp, body = f.do("POST", "/api/syncs", "application/json", `{"subtitles":"/media/c.srt","video":"/media/c.mkv"}`)
	if resp.StatusCode != http.StatusCreated || body["id"] != float64(4) {
		t.Errorf("POST /api/syncs as JSON = %d %v", resp.StatusCode, body)
	}
}

func TestAddRefused(t *testing.T) {
	f := newFixture(t)
	// Bazarr since 1.6.2, with a command that puts placeholders inside
	// arguments.
	form := url.Values{"subtitles": {"{{subtitles}}"}, "video": {"{{episode}}"}}.Encode()
	resp, body := f.do("POST", "/api/syncs", "application/x-www-form-urlencoded", form)
	if resp.StatusCode != http.StatusUnprocessableEntity || body["problems"].(map[string]any)["subtitles"] == nil {
		t.Errorf("POST /api/syncs = %d %v", resp.StatusCode, body)
	}
	if !strings.Contains(f.log.String(), "sync request refused") || !strings.Contains(f.log.String(), "{{subtitles}}") {
		t.Errorf("the refusal is not logged:\n%s", f.log)
	}

	if resp, _ := f.do("POST", "/api/syncs", "text/plain", "x"); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("POST /api/syncs as text = %d", resp.StatusCode)
	}
	// syncharr 1's API, which Bazarr calls until its command is updated.
	if resp, body := f.do("GET", "/sync-request?sub=/a.srt&media=/a.mkv&synchedSub=/a.srt", "", ""); resp.StatusCode != http.StatusGone || !strings.Contains(body["error"].(string), "POST /api/syncs") {
		t.Errorf("GET /sync-request = %d %v, want 410", resp.StatusCode, body)
	}
	if !strings.Contains(f.log.String(), "Bazarr calls syncharr 1's API") {
		t.Errorf("the call to syncharr 1's API is not logged:\n%s", f.log)
	}
}

func TestCrossOriginRefused(t *testing.T) {
	f := newFixture(t)
	resp, _ := f.do("POST", "/api/syncs", "application/x-www-form-urlencoded", "subtitles=/a.srt&video=/a.mkv",
		"Sec-Fetch-Site", "cross-site", "Origin", "https://evil.example")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-site POST = %d, want 403", resp.StatusCode)
	}
	resp, _ = f.do("POST", "/api/syncs/2/cancel", "", "", "Sec-Fetch-Site", "same-origin")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("same-origin POST = %d, want 200", resp.StatusCode)
	}
	resp, _ = f.do("GET", "/api/syncs", "", "", "Sec-Fetch-Site", "cross-site")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("cross-site GET = %d, want 200", resp.StatusCode)
	}
}

func TestList(t *testing.T) {
	f := newFixture(t)
	resp, body := f.do("GET", "/api/syncs?before=10&limit=20&status=failed&q=toy", "", "")
	if resp.StatusCode != http.StatusOK || body["more"] != true {
		t.Fatalf("GET /api/syncs = %d %v", resp.StatusCode, body)
	}
	if want := (store.Filter{Before: 10, Limit: 20, Status: job.Failed, Search: "toy"}); f.syncs.filter != want {
		t.Errorf("filter = %+v, want %+v", f.syncs.filter, want)
	}
	syncs := body["syncs"].([]any)
	done := syncs[1].(map[string]any)
	if done["title"] != "M (2026)" || done["language"] != "pt-BR" || done["log"] != nil || done["finishedAt"] == nil {
		t.Errorf("job = %v", done)
	}
	result := done["result"].(map[string]any)
	if result["offsetSeconds"] != -3.16 || result["changed"] != true || result["reference"] != "audio" {
		t.Errorf("result = %v", result)
	}
	if running := syncs[0].(map[string]any); running["result"] != nil || running["finishedAt"] != nil {
		t.Errorf("running job = %v", running)
	}

	for _, q := range []string{"before=x", "limit=0", "limit=500", "status=lost"} {
		if resp, _ := f.do("GET", "/api/syncs?"+q, "", ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /api/syncs?%s = %d, want 400", q, resp.StatusCode)
		}
	}
	if _, body := f.do("GET", "/api/syncs", "", ""); f.syncs.filter.Limit != defaultLimit || body == nil {
		t.Errorf("default limit = %d", f.syncs.filter.Limit)
	}
}

func TestJobActions(t *testing.T) {
	f := newFixture(t)
	resp, body := f.do("GET", "/api/syncs/1", "", "")
	if resp.StatusCode != http.StatusOK || body["log"] != "score: 7226.000\n" {
		t.Errorf("GET /api/syncs/1 = %d %v", resp.StatusCode, body)
	}
	tests := []struct {
		method, target string
		want           int
	}{
		{"GET", "/api/syncs/9", http.StatusNotFound},
		{"GET", "/api/syncs/x", http.StatusBadRequest},
		{"POST", "/api/syncs/1/retry", http.StatusCreated},
		{"POST", "/api/syncs/2/retry", http.StatusConflict},
		{"POST", "/api/syncs/9/retry", http.StatusNotFound},
		{"POST", "/api/syncs/1/cancel", http.StatusConflict},
		{"POST", "/api/syncs/2/cancel", http.StatusOK},
		{"POST", "/api/syncs/9/cancel", http.StatusNotFound},
		{"DELETE", "/api/syncs/1", http.StatusNotFound},
		{"GET", "/api/nothing", http.StatusNotFound},
	}
	for _, tt := range tests {
		if resp, body := f.do(tt.method, tt.target, "", ""); resp.StatusCode != tt.want {
			t.Errorf("%s %s = %d %v, want %d", tt.method, tt.target, resp.StatusCode, body, tt.want)
		}
	}
}

func TestStatus(t *testing.T) {
	f := newFixture(t)
	_, body := f.do("GET", "/api/status", "", "")
	if body["queued"] != float64(1) || body["notifications"] != true || body["syncing"] != nil || body["ffsubsync"].(map[string]any)["version"] != "0.5.1" {
		t.Errorf("GET /api/status = %v", body)
	}

	f.syncs.running = &queue.Running{Job: f.syncs.jobs[2], Progress: ffsubsync.Progress{Phase: ffsubsync.ReadingAudio, Percent: 45}}
	_, body = f.do("GET", "/api/status", "", "")
	syncing, _ := body["syncing"].(map[string]any)
	if syncing["id"] != float64(2) || syncing["phase"] != "audio" || syncing["percent"] != float64(45) || syncing["title"] != "a" {
		t.Errorf("syncing = %v", syncing)
	}
}

func TestSettings(t *testing.T) {
	f := newFixture(t)
	_, body := f.do("GET", "/api/settings", "", "")
	s := body["settings"].(map[string]any)
	if s["telegram"].(map[string]any)["token"] != "" || body["secrets"].(map[string]any)["telegram.token"] != true {
		t.Errorf("GET /api/settings = %v, want the token hidden", body)
	}

	resp, body := f.do("PUT", "/api/settings", "application/json", `{"maxOffsetSeconds": 120}`)
	if resp.StatusCode != http.StatusOK || f.settings.s.MaxOffsetSeconds != 120 || f.settings.s.Telegram.Token != "secret" {
		t.Errorf("PUT /api/settings = %d %v, saved %+v", resp.StatusCode, body, f.settings.s)
	}
	resp, body = f.do("PUT", "/api/settings", "application/json", `{"maxOffsetSeconds": 1}`)
	if resp.StatusCode != http.StatusUnprocessableEntity || body["problems"].(map[string]any)["maxOffsetSeconds"] == nil {
		t.Errorf("PUT /api/settings invalid = %d %v", resp.StatusCode, body)
	}
	if resp, _ := f.do("PUT", "/api/settings", "application/json", `{"unknown": 1}`); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("PUT /api/settings with an unknown field = %d", resp.StatusCode)
	}
	if resp, _ := f.do("PUT", "/api/settings", "application/x-www-form-urlencoded", `maxOffsetSeconds=1`); resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("PUT /api/settings as a form = %d", resp.StatusCode)
	}

	resp, _ = f.do("POST", "/api/settings/telegram/test", "application/json", `{"chatId": "2"}`)
	if resp.StatusCode != http.StatusNoContent || f.settings.tested == nil || f.settings.tested.ChatID != "2" {
		t.Errorf("POST /api/settings/telegram/test = %d, tested %+v", resp.StatusCode, f.settings.tested)
	}
}

func TestUI(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/", "/settings", "/index.html"} {
		resp, _ := f.do("GET", path, "", "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("GET %s = %d, %q", path, resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
	resp, _ := f.do("GET", "/assets/app-1.js", "", "")
	if resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("GET an asset: Cache-Control %q", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("security headers missing")
	}
}
