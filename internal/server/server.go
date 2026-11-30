// Package server serves the web UI, where the syncs are followed and
// syncharr is set up, and the JSON API behind it, which Bazarr also calls to
// ask for syncs.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/rrvieira/syncharr/internal/job"
	"github.com/rrvieira/syncharr/internal/queue"
	"github.com/rrvieira/syncharr/internal/settings"
	"github.com/rrvieira/syncharr/internal/store"
)

const (
	// maxBody bounds the size of request bodies.
	maxBody = 64 << 10
	// defaultLimit and maxLimit bound how many jobs a page of the list has.
	defaultLimit = 50
	maxLimit     = 200
)

// Syncs are the sync jobs.
type Syncs interface {
	// Add queues a job, or returns the one queued already for the same
	// subtitles, and false. It returns job.Problems when the paths can't
	// be synced.
	Add(ctx context.Context, subtitles, video string) (job.Job, bool, error)
	// Retry queues a finished job again, as Add does.
	Retry(ctx context.Context, id int64) (job.Job, bool, error)
	// Cancel cancels a queued or running job.
	Cancel(ctx context.Context, id int64) (job.Job, error)
	Job(ctx context.Context, id int64) (job.Job, string, error)
	Jobs(ctx context.Context, f store.Filter) ([]job.Job, bool, error)
	Status(ctx context.Context) (queue.Status, error)
}

// SettingsService keeps the settings, and puts changes to them into effect.
type SettingsService interface {
	Settings() settings.Settings
	// UpdateSettings changes the settings to s, as settings.Settings.Update
	// does, and returns them as saved. It returns settings.Problems, and
	// changes nothing, when s cannot be used.
	UpdateSettings(ctx context.Context, s settings.Settings) (settings.Settings, error)
	// TestTelegram sends a test message as t says, with the saved bot token
	// when t has none. It returns settings.Problems when t cannot be used.
	TestTelegram(ctx context.Context, t settings.Telegram) error
}

// Tool tells about the ffsubsync that syncs: its version, or why it can't
// be run, and what keeps it from working its best.
type Tool struct {
	Version string
	Error   string
	Warning string
}

// Services are what the API relies on.
type Services struct {
	Syncs    Syncs
	Settings SettingsService
	Tool     Tool
}

type server struct {
	Services
	logger *slog.Logger
}

// New returns the handler of the web UI and of its API, which relies on svc.
// assets holds the built UI and must contain index.html.
func New(svc Services, assets fs.FS, logger *slog.Logger) (http.Handler, error) {
	ui, err := spa(assets)
	if err != nil {
		return nil, err
	}
	s := &server{Services: svc, logger: logger}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/syncs", s.list)
	mux.HandleFunc("POST /api/syncs", s.add)
	mux.HandleFunc("GET /api/syncs/{id}", s.get)
	mux.HandleFunc("POST /api/syncs/{id}/retry", s.retry)
	mux.HandleFunc("POST /api/syncs/{id}/cancel", s.cancel)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("PUT /api/settings", s.updateSettings)
	mux.HandleFunc("POST /api/settings/telegram/test", s.testTelegram)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" /api/", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "not found")
		})
	}
	mux.HandleFunc("GET /sync-request", s.legacy)
	mux.Handle("GET /", ui)

	// Other sites can't have browsers send syncharr requests that change
	// anything: Bazarr's curl sends no Origin or Sec-Fetch-Site, and passes.
	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusForbidden, "cross-origin requests are not allowed")
	}))
	return withHeaders(cop.Handler(mux)), nil
}

func (s *server) status(w http.ResponseWriter, r *http.Request) {
	st, err := s.Syncs.Status(r.Context())
	if err != nil {
		s.internalError(w, "reading the status", err)
		return
	}
	resp := statusJSON{Queued: st.Queued, FFsubsync: ffsubsyncJSON(s.Tool)}
	if st.Running != nil {
		resp.Syncing = &syncingJSON{
			jobJSON: toJobJSON(st.Running.Job),
			Phase:   string(st.Running.Progress.Phase),
			Percent: st.Running.Progress.Percent,
		}
	}
	if cfg, err := s.Settings.Settings().Config(); err == nil {
		resp.Notifications = cfg.Telegram != nil
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.Filter{Limit: defaultLimit, Search: q.Get("q")}
	if v := q.Get("before"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusBadRequest, "invalid before: expected a job ID")
			return
		}
		f.Before = id
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > maxLimit {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid limit: expected 1 to %d", maxLimit))
			return
		}
		f.Limit = n
	}
	if v := job.Status(q.Get("status")); v != "" {
		if !slices.Contains([]job.Status{job.Queued, job.Running, job.Done, job.Failed, job.Canceled}, v) {
			writeError(w, http.StatusBadRequest, "invalid status")
			return
		}
		f.Status = v
	}
	jobs, more, err := s.Syncs.Jobs(r.Context(), f)
	if err != nil {
		s.internalError(w, "listing jobs", err)
		return
	}
	resp := listJSON{Syncs: make([]jobJSON, len(jobs)), More: more}
	for i, j := range jobs {
		resp.Syncs[i] = toJobJSON(j)
	}
	writeJSON(w, http.StatusOK, resp)
}

// add queues a sync. Bazarr asks with a form, as curl --data-urlencode
// sends it; JSON works too.
func (s *server) add(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Subtitles string `json:"subtitles"`
		Video     string `json:"video"`
	}
	switch mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt {
	case "application/x-www-form-urlencoded":
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		if err := r.ParseForm(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid form: "+err.Error())
			return
		}
		req.Subtitles, req.Video = r.PostForm.Get("subtitles"), r.PostForm.Get("video")
	case "application/json":
		if !decodeBody(w, r, &req) {
			return
		}
	default:
		writeError(w, http.StatusUnsupportedMediaType, "send subtitles and video as a form, as curl --data-urlencode does, or as JSON")
		return
	}

	j, added, err := s.Syncs.Add(r.Context(), req.Subtitles, req.Video)
	if p, ok := errors.AsType[job.Problems](err); ok {
		// Bazarr's log only has curl's status: the reason is told here.
		s.logger.Warn("sync request refused", "subtitles", req.Subtitles, "video", req.Video, "problems", fields(p))
		writeProblems(w, p)
		return
	}
	if err != nil {
		s.internalError(w, "queuing a sync", err)
		return
	}
	writeJSON(w, addedStatus(added), toJobJSON(j))
}

// legacy answers the requests of syncharr 1's API, which Bazarr sends until
// its post-processing command is updated: they are logged, since Bazarr's
// own log only shows curl's status.
func (s *server) legacy(w http.ResponseWriter, r *http.Request) {
	s.logger.Warn("Bazarr calls syncharr 1's API: update its post-processing command, as the web page's settings show",
		"subtitles", r.URL.Query().Get("sub"))
	writeError(w, http.StatusGone, "syncharr 2 takes POST /api/syncs: update Bazarr's post-processing command, as syncharr's settings page shows")
}

func (s *server) get(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	j, log, err := s.Syncs.Job(r.Context(), id)
	if s.writeJobError(w, "reading a job", id, err) {
		return
	}
	resp := toJobJSON(j)
	resp.Log = &log
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) retry(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	j, added, err := s.Syncs.Retry(r.Context(), id)
	if p, ok := errors.AsType[job.Problems](err); ok {
		writeProblems(w, p)
		return
	}
	if s.writeJobError(w, "retrying a job", id, err) {
		return
	}
	writeJSON(w, addedStatus(added), toJobJSON(j))
}

func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	j, err := s.Syncs.Cancel(r.Context(), id)
	if s.writeJobError(w, "canceling a job", id, err) {
		return
	}
	writeJSON(w, http.StatusOK, toJobJSON(j))
}

func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, settingsToJSON(s.Settings.Settings()))
}

// updateSettings replaces the settings. Those left out of the request keep
// their values, as does the bot token left empty.
func (s *server) updateSettings(w http.ResponseWriter, r *http.Request) {
	next, _ := s.Settings.Settings().Redacted()
	if !decodeBody(w, r, &next) {
		return
	}
	saved, err := s.Settings.UpdateSettings(r.Context(), next)
	if problems, ok := settings.AsProblems(err); ok {
		writeProblems(w, problems)
		return
	}
	if err != nil {
		s.internalError(w, "saving settings", err)
		return
	}
	writeJSON(w, http.StatusOK, settingsToJSON(saved))
}

// testTelegram sends a test message as the request says, which tells
// whether the reports arrive.
func (s *server) testTelegram(w http.ResponseWriter, r *http.Request) {
	var t settings.Telegram
	if !decodeBody(w, r, &t) {
		return
	}
	err := s.Settings.TestTelegram(r.Context(), t)
	if problems, ok := settings.AsProblems(err); ok {
		writeProblems(w, problems)
		return
	}
	if err != nil {
		s.logger.Warn("sending a test message", "error", err)
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeJobError replies with err, if not nil, and reports whether it did.
func (s *server) writeJobError(w http.ResponseWriter, doing string, id int64, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, queue.ErrNotFound):
		writeError(w, http.StatusNotFound, fmt.Sprintf("No sync %d", id))
	case errors.Is(err, queue.ErrFinished):
		writeError(w, http.StatusConflict, "This sync is over already")
	case errors.Is(err, queue.ErrNotFinished):
		writeError(w, http.StatusConflict, "This sync isn't over yet")
	case errors.Is(err, context.Canceled):
		// The client went away.
	default:
		s.internalError(w, doing, err)
	}
	return true
}

func (s *server) internalError(w http.ResponseWriter, doing string, err error) {
	s.logger.Error(doing, "error", err)
	writeError(w, http.StatusInternalServerError, err.Error())
}

func addedStatus(added bool) int {
	if added {
		return http.StatusCreated
	}
	return http.StatusOK
}

// jobID returns the job ID in the path of r. When it is invalid, it replies
// with an error and returns false.
func jobID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid sync ID")
		return 0, false
	}
	return id, true
}

// fields lists the problems of a request for the log.
func fields(p job.Problems) string {
	var parts []string
	for _, field := range slices.Sorted(maps.Keys(p)) {
		parts = append(parts, field+": "+p[field])
	}
	return strings.Join(parts, "; ")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// A failed write means the client went away: there is nothing to do.
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeProblems replies that the request has problems, by field.
func writeProblems(w http.ResponseWriter, problems map[string]string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error":    "Some fields are missing or invalid",
		"problems": problems,
	})
}

// decodeBody decodes the JSON body of r into v. When it can't, it replies with
// an error and returns false.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "expected a JSON body")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func withHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// spa serves the built web UI. Paths that aren't files in assets get
// index.html, so the UI can route /settings itself.
func spa(assets fs.FS) (http.Handler, error) {
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		return nil, fmt.Errorf("server: loading the web UI: %w", err)
	}
	files := http.FileServerFS(assets)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if info, err := fs.Stat(assets, name); err == nil && info.Mode().IsRegular() && name != "index.html" {
			if strings.HasPrefix(name, "assets/") {
				// Vite names assets after their content.
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	}), nil
}
