// Package telegram tells, through a bot, in a Telegram chat or a topic of
// one, how each sync went, or a summary of many.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rrvieira/syncharr/internal/job"
)

const (
	apiURL = "https://api.telegram.org"

	// maxAttempts bounds how many times a message is sent when Telegram
	// asks to retry later.
	maxAttempts = 3
	// maxText bounds how much of a title or an error is told, to stay well
	// below Telegram's limit of 4096 characters.
	maxText = 300
	// maxResponse bounds how much of a response is read.
	maxResponse = 1 << 20
)

// Client sends messages to a Telegram chat through a bot.
type Client struct {
	token   string
	chatID  int64
	topicID int64
	pageURL string
	http    *http.Client
	baseURL string
	sleep   func(context.Context, time.Duration) error
}

// New returns a Client that sends messages as the bot with the given token
// to the chat with the given ID, in the topic with the given ID unless 0.
// Messages link to pageURL, syncharr's page, unless empty.
func New(token string, chatID, topicID int64, pageURL string, hc *http.Client) *Client {
	return &Client{
		token:   token,
		chatID:  chatID,
		topicID: topicID,
		pageURL: pageURL,
		http:    hc,
		baseURL: apiURL,
		sleep:   sleep,
	}
}

// Notify tells how the finished job j went.
func (c *Client) Notify(ctx context.Context, j job.Job) error {
	var b strings.Builder
	switch {
	case j.Status == job.Failed:
		b.WriteString("❌ <b>Couldn't sync</b>")
	case j.Result.Changed():
		b.WriteString("✅ <b>Synced</b>")
	default:
		b.WriteString("✅ <b>Already in sync</b>")
	}
	if lang := job.LanguageLabel(job.Language(j.Subtitles, j.Video)); lang != "" {
		b.WriteString(" · " + esc(lang))
	}
	b.WriteString("\n" + esc(shorten(job.Title(j.Video))))

	if j.Status == job.Failed {
		b.WriteString("\n<i>" + esc(shorten(j.Error)) + "</i>")
	} else {
		var parts []string
		if shift := Shift(j.Result.Offset); shift != "" {
			parts = append(parts, shift)
		}
		if j.Result.Scale != 1 {
			parts = append(parts, fmt.Sprintf("timing stretched ×%.3f", j.Result.Scale))
		}
		if j.Result.Reference == job.EmbeddedSubtitles {
			parts = append(parts, "against the video's subtitles")
		} else {
			parts = append(parts, "against the audio")
		}
		if d := j.Duration(); d > 0 {
			parts = append(parts, "in "+Duration(d))
		}
		b.WriteString("\n" + esc(strings.Join(parts, " · ")))
	}
	if c.pageURL != "" {
		b.WriteString("\n" + link(c.pageURL, "syncharr"))
	}
	return c.send(ctx, b.String(), false)
}

// SendTest sends a message telling that the reports arrive.
func (c *Client) SendTest(ctx context.Context) error {
	msg := "✅ <b>syncharr</b> tells here how its syncs go."
	if c.pageURL != "" {
		msg += "\n" + link(c.pageURL, "Open syncharr")
	}
	return c.send(ctx, msg, false)
}

// Shift tells how far subtitles were shifted: "3.16 s earlier", or "" for
// not at all.
func Shift(d time.Duration) string {
	if d == 0 {
		return ""
	}
	dir := "later"
	if d < 0 {
		dir, d = "earlier", -d
	}
	s := fmt.Sprintf("%.3f", d.Seconds())
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s + " s " + dir
}

// Duration tells how long something took: "under a second", "38 s",
// "4 min 5 s" or "1 h 2 min".
func Duration(d time.Duration) string {
	s := int(math.Round(d.Seconds()))
	switch {
	case s < 1:
		return "under a second"
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		if s%60 == 0 {
			return fmt.Sprintf("%d min", s/60)
		}
		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}
	return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
}

// send sends an HTML message, without a sound if it is silent, waiting and
// trying again when Telegram reports that too many messages were sent.
func (c *Client) send(ctx context.Context, text string, silent bool) error {
	msg := map[string]any{
		"chat_id":              c.chatID,
		"text":                 text,
		"parse_mode":           "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if c.topicID != 0 {
		msg["message_thread_id"] = c.topicID
	}
	if silent {
		msg["disable_notification"] = true
	}
	for attempt := 1; ; attempt++ {
		err := c.call(ctx, "sendMessage", msg)
		ae, ok := errors.AsType[*apiError](err)
		if err == nil || !ok || ae.retryAfter == 0 || attempt == maxAttempts {
			return err
		}
		if err := c.sleep(ctx, ae.retryAfter); err != nil {
			return err
		}
	}
}

// apiError is an error Telegram reported.
type apiError struct {
	method      string
	description string
	retryAfter  time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("telegram: %s: %s", e.method, e.description)
}

// call calls a method of the Bot API with params.
//
// Errors never include the request URL, which holds the bot token.
func (c *Client) call(ctx context.Context, method string, params any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("telegram: %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		// The URL may be the culprit, so the error is not passed on.
		return fmt.Errorf("telegram: %s: invalid request; check the bot token", method)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("telegram: %s: %w", method, err)
	}
	defer resp.Body.Close()

	var r struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&r); err != nil {
		return fmt.Errorf("telegram: %s: unexpected response, status %d", method, resp.StatusCode)
	}
	if !r.OK {
		if r.Description == "" {
			r.Description = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return &apiError{method: method, description: r.Description, retryAfter: time.Duration(r.Parameters.RetryAfter) * time.Second}
	}
	return nil
}

func link(href, text string) string {
	return `<a href="` + esc(href) + `">` + esc(text) + `</a>`
}

func esc(s string) string {
	return html.EscapeString(s)
}

// shorten returns s, cut to maxText characters with an ellipsis if it is
// longer.
func shorten(s string) string {
	if r := []rune(s); len(r) > maxText {
		return strings.TrimSpace(string(r[:maxText-1])) + "…"
	}
	return s
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
