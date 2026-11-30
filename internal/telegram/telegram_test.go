package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

// fakeAPI is a Bot API that records the messages sent, and answers with
// replies in turn, then with success.
type fakeAPI struct {
	t       *testing.T
	mu      sync.Mutex
	sent    []map[string]any
	replies []string
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/botTOKEN/sendMessage" || r.Method != http.MethodPost {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}
	var msg map[string]any
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		f.t.Error(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, msg)
	reply := `{"ok":true,"result":{}}`
	if len(f.replies) > 0 {
		reply, f.replies = f.replies[0], f.replies[1:]
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(reply))
}

func newClient(t *testing.T, api *fakeAPI, topic int64, pageURL string) *Client {
	api.t = t
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c := New("TOKEN", 395669, topic, pageURL, srv.Client())
	c.baseURL = srv.URL
	c.sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

var (
	started = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	video   = "/media/movies/Toy Story 5 (2026) {imdb-tt29355505}/Toy Story 5 (2026) {imdb-tt29355505} [Bluray-2160p]-TRUNKS.mkv"
	subs    = "/media/movies/Toy Story 5 (2026) {imdb-tt29355505}/Toy Story 5 (2026) {imdb-tt29355505} [Bluray-2160p]-TRUNKS.pt-BR.hi.srt"
)

func TestNotify(t *testing.T) {
	tests := []struct {
		name string
		job  job.Job
		want string
	}{
		{
			"synced",
			job.Job{Status: job.Done, Result: job.Result{Reference: job.EmbeddedSubtitles, Offset: -3160 * time.Millisecond, Scale: 1.001}, FinishedAt: started.Add(38 * time.Second)},
			"✅ <b>Synced</b> · pt-BR HI\nToy Story 5 (2026)\n3.16 s earlier · timing stretched ×1.001 · against the video&#39;s subtitles · in 38 s\n<a href=\"http://nas:6766\">syncharr</a>",
		},
		{
			"in sync",
			job.Job{Status: job.Done, Result: job.Result{Reference: job.Audio, Scale: 1}, FinishedAt: started.Add(28*time.Minute + 3*time.Second)},
			"✅ <b>Already in sync</b> · pt-BR HI\nToy Story 5 (2026)\nagainst the audio · in 28 min 3 s\n<a href=\"http://nas:6766\">syncharr</a>",
		},
		{
			"failed",
			job.Job{Status: job.Failed, Error: "No speech was found in the video's audio, to sync <against>", FinishedAt: started.Add(time.Minute)},
			"❌ <b>Couldn't sync</b> · pt-BR HI\nToy Story 5 (2026)\n<i>No speech was found in the video&#39;s audio, to sync &lt;against&gt;</i>\n<a href=\"http://nas:6766\">syncharr</a>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			c := newClient(t, api, 0, "http://nas:6766")
			j := tt.job
			j.Subtitles, j.Video, j.StartedAt = subs, video, started
			if err := c.Notify(context.Background(), j); err != nil {
				t.Fatal(err)
			}
			if len(api.sent) != 1 {
				t.Fatalf("sent %d messages", len(api.sent))
			}
			msg := api.sent[0]
			if msg["text"] != tt.want {
				t.Errorf("text =\n%s\nwant\n%s", msg["text"], tt.want)
			}
			if msg["chat_id"] != float64(395669) || msg["parse_mode"] != "HTML" {
				t.Errorf("message = %v", msg)
			}
			if _, ok := msg["message_thread_id"]; ok {
				t.Error("message sent to a topic")
			}
		})
	}
}

func TestSendToTopicWithoutPage(t *testing.T) {
	api := &fakeAPI{}
	c := newClient(t, api, 7, "")
	if err := c.SendTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	msg := api.sent[0]
	if msg["message_thread_id"] != float64(7) || strings.Contains(msg["text"].(string), "<a ") {
		t.Errorf("message = %v", msg)
	}
}

func TestRetryAfter(t *testing.T) {
	api := &fakeAPI{replies: []string{`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 3","parameters":{"retry_after":3}}`}}
	c := newClient(t, api, 0, "")
	if err := c.SendTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(api.sent) != 2 {
		t.Errorf("sent %d times, want 2", len(api.sent))
	}
}

func TestErrorsHideTheToken(t *testing.T) {
	api := &fakeAPI{replies: []string{`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`}}
	c := newClient(t, api, 0, "")
	err := c.SendTest(context.Background())
	if err == nil || err.Error() != "telegram: sendMessage: Bad Request: chat not found" {
		t.Errorf("SendTest() error = %v", err)
	}

	c.baseURL = "http://127.0.0.1:1"
	if err := c.SendTest(context.Background()); err == nil || strings.Contains(err.Error(), "TOKEN") {
		t.Errorf("SendTest() error = %v, want one without the token", err)
	}
}

func TestShift(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                        "",
		3 * time.Second:          "3 s later",
		-3160 * time.Millisecond: "3.16 s earlier",
		45140 * time.Millisecond: "45.14 s later",
		time.Millisecond:         "0.001 s later",
	} {
		if got := Shift(d); got != want {
			t.Errorf("Shift(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		400 * time.Millisecond: "under a second",
		38 * time.Second:       "38 s",
		2 * time.Minute:        "2 min",
		245 * time.Second:      "4 min 5 s",
		62 * time.Minute:       "1 h 2 min",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%s) = %q, want %q", d, got, want)
		}
	}
}
