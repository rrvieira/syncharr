// Package settings holds what syncharr is set up with on its web page: where
// its Telegram reports go, and how far subtitles may be shifted. They are
// saved in the database, and can change while syncharr runs.
package settings

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The bounds of MaxOffsetSeconds.
const (
	MinOffsetSeconds = 5
	MaxOffsetSeconds = 600
)

const (
	// defaultSummaryTime is late enough for the summary to tell about the
	// evening and the night before.
	defaultSummaryTime = "09:00"
	// clock is how a time of day is written.
	clock = "15:04"
)

// Settings are the settings as saved and edited. They are stored as JSON:
// their field names must not change.
type Settings struct {
	Telegram Telegram `json:"telegram"`
	// MaxOffsetSeconds is how far, at most, subtitles are shifted. Further
	// shifts are not even looked for.
	MaxOffsetSeconds int `json:"maxOffsetSeconds"`
}

// Telegram tells where the reports of the syncs go. They go nowhere while
// the token and the chat are both empty.
type Telegram struct {
	// Token is the token of the bot that sends the reports, and ChatID the
	// numeric ID of the chat they are sent to.
	Token  string `json:"token"`
	ChatID string `json:"chatId"`
	// TopicID is the numeric ID of the topic of the chat, if it is a group
	// with topics and the reports go to one.
	TopicID string `json:"topicId"`
	// PageURL is the address of the web page the reports link to, as
	// reached from where they are read. Without it, they link nowhere.
	PageURL string `json:"pageUrl"`
	// OnlyFailures limits the reports to the syncs that failed.
	OnlyFailures bool `json:"onlyFailures"`
	// DailySummary has the syncs told once a day, at SummaryTime, in a single
	// silent message, instead of each as it ends.
	DailySummary bool `json:"dailySummary"`
	// SummaryTime is a time of day, as "09:00".
	SummaryTime string `json:"summaryTime"`
}

// Defaults returns the settings syncharr starts with: no Telegram, and
// ffsubsync's own maximum shift.
func Defaults() Settings {
	return Settings{Telegram: Telegram{SummaryTime: defaultSummaryTime}, MaxOffsetSeconds: 60}
}

// Config is what valid settings configure.
type Config struct {
	// Telegram is nil when the reports go nowhere.
	Telegram  *TelegramConfig
	MaxOffset time.Duration
}

// TelegramConfig is where the reports go.
type TelegramConfig struct {
	Token  string
	ChatID int64
	// TopicID is 0 for none.
	TopicID      int64
	PageURL      string
	OnlyFailures bool
	// SummaryAt is the time of day of the daily summary, as "09:00", or ""
	// for each sync to be told as it ends.
	SummaryAt string
}

// Config returns what s configures, or Problems telling what is missing or
// invalid in it.
func (s Settings) Config() (Config, error) {
	s = s.Normalized()
	c := checker{problems: Problems{}}
	cfg := Config{MaxOffset: c.maxOffset("maxOffsetSeconds", s.MaxOffsetSeconds)}
	if t := s.Telegram; t.Token != "" || t.ChatID != "" {
		cfg.Telegram = &TelegramConfig{
			Token:        c.required("telegram.token", t.Token),
			ChatID:       c.chatID("telegram.chatId", t.ChatID),
			TopicID:      c.topicID("telegram.topicId", t.TopicID),
			PageURL:      c.url("telegram.pageUrl", t.PageURL),
			OnlyFailures: t.OnlyFailures,
		}
		if t.DailySummary {
			cfg.Telegram.SummaryAt = c.time("telegram.summaryTime", t.SummaryTime)
		}
	} else {
		c.url("telegram.pageUrl", t.PageURL)
		if t.TopicID != "" {
			c.problems.add("telegram.chatId", "Required with a topic")
		}
	}
	if len(c.problems) > 0 {
		return Config{}, c.problems
	}
	return cfg, nil
}

// Update returns next, as it replaces s. The bot token, left empty in next,
// is kept from s unless next has no chat either, which turns the reports
// off. It returns Problems when next cannot be used, in which case nothing
// must change.
func (s Settings) Update(next Settings) (Settings, error) {
	next = next.Normalized()
	if next.Telegram.Token == "" && next.Telegram.ChatID != "" {
		next.Telegram.Token = s.Telegram.Token
	}
	if _, err := next.Config(); err != nil {
		return Settings{}, err
	}
	return next, nil
}

// Redacted returns a copy of s without its credentials, which never leave
// syncharr, and tells which of them are set, by field.
func (s Settings) Redacted() (Settings, map[string]bool) {
	set := map[string]bool{"telegram.token": s.Telegram.Token != ""}
	s.Telegram.Token = ""
	return s, set
}

// Normalized returns s with surrounding spaces trimmed, the page address
// without a trailing slash, and the time of the daily summary as browsers take
// it, "09:00" for "9:00". While the summary is off, when nothing tells that its
// time is missing, it is the default.
func (s Settings) Normalized() Settings {
	s.Telegram.Token = strings.TrimSpace(s.Telegram.Token)
	s.Telegram.ChatID = strings.TrimSpace(s.Telegram.ChatID)
	s.Telegram.TopicID = strings.TrimSpace(s.Telegram.TopicID)
	s.Telegram.PageURL = strings.TrimRight(strings.TrimSpace(s.Telegram.PageURL), "/")
	s.Telegram.SummaryTime = strings.TrimSpace(s.Telegram.SummaryTime)
	if t, err := time.Parse(clock, s.Telegram.SummaryTime); err == nil {
		s.Telegram.SummaryTime = t.Format(clock)
	} else if !s.Telegram.DailySummary {
		s.Telegram.SummaryTime = defaultSummaryTime
	}
	return s
}

// Problems tells what is missing or invalid in settings, by field. Fields are
// named by their JSON path, e.g. "telegram.chatId", and the messages are
// shown on the web page as they are.
type Problems map[string]string

func (p Problems) Error() string {
	var b strings.Builder
	b.WriteString("invalid settings")
	for i, field := range slices.Sorted(maps.Keys(p)) {
		sep := "; "
		if i == 0 {
			sep = ": "
		}
		fmt.Fprintf(&b, "%s%s: %s", sep, field, p[field])
	}
	return b.String()
}

// add records a problem of field, unless it has one already.
func (p Problems) add(field, msg string) {
	if _, ok := p[field]; !ok {
		p[field] = msg
	}
}

// AsProblems returns the Problems err holds, if any.
func AsProblems(err error) (Problems, bool) {
	return errors.AsType[Problems](err)
}

// checker checks values and collects what is wrong with them.
type checker struct {
	problems Problems
}

func (c *checker) required(field, v string) string {
	if v == "" {
		c.problems.add(field, "Required")
	}
	return v
}

func (c *checker) chatID(field, v string) int64 {
	if c.required(field, v) == "" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		c.problems.add(field, "Enter the numeric ID of the chat, like 123456789 or -1001234567890 for a group")
	}
	return n
}

func (c *checker) topicID(field, v string) int64 {
	if v == "" {
		return 0
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		c.problems.add(field, "Enter the numeric ID of the topic, or leave it empty")
	}
	return n
}

// url checks an optional web address.
func (c *checker) url(field, v string) string {
	if v == "" {
		return ""
	}
	if u, err := url.Parse(v); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		c.problems.add(field, "Enter an address starting with http:// or https://")
	}
	return v
}

func (c *checker) time(field, v string) string {
	if _, err := time.Parse(clock, v); err != nil {
		c.problems.add(field, "Enter a time of day, like "+defaultSummaryTime)
	}
	return v
}

func (c *checker) maxOffset(field string, seconds int) time.Duration {
	if seconds < MinOffsetSeconds || seconds > MaxOffsetSeconds {
		c.problems.add(field, fmt.Sprintf("Enter from %d to %d seconds", MinOffsetSeconds, MaxOffsetSeconds))
	}
	return time.Duration(seconds) * time.Second
}
