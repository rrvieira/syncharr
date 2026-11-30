// Package config loads how syncharr is deployed from environment variables:
// where its database is and how much it logs. Everything else is set on its
// web page. The variables that used to set it, in syncharr 1, are imported
// on the first start.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/rrvieira/syncharr/internal/settings"
)

// Config is how syncharr is deployed.
type Config struct {
	DatabasePath string
	LogLevel     slog.Level

	// Warnings tell about variables that are set but no longer used.
	Warnings []string
}

// retired are the variables of syncharr 1 that no setting replaces, and
// why.
var retired = map[string]string{
	"SYNC_TOOLS":           "only ffsubsync syncs subtitles now",
	"SYNC_VERBOSE_SETTING": "the log of each sync is on the web page",
	"LOG_CONSOLE_ENABLED":  "syncharr logs to its standard output",
	"PUID":                 "run the container as that user instead, e.g. with Docker's --user",
	"PGID":                 "run the container as that group instead, e.g. with Docker's --user",
}

// Load reads the configuration with getenv, typically os.Getenv. It reports
// every invalid variable at once.
func Load(getenv func(string) string) (Config, error) {
	e := env{getenv: getenv}
	c := Config{
		DatabasePath: e.string("DATABASE_PATH", "syncharr.db"),
		LogLevel:     e.logLevel("LOG_LEVEL", slog.LevelInfo),
	}
	if err := errors.Join(e.errs...); err != nil {
		return Config{}, fmt.Errorf("invalid configuration:\n%w", err)
	}
	for _, name := range slices.Sorted(maps.Keys(retired)) {
		if _, ok := e.lookup(name); ok {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s is no longer used: %s", name, retired[name]))
		}
	}
	return c, nil
}

// ImportSettings returns the settings that the environment variables read
// with getenv set, as syncharr 1 was configured: the defaults, changed by
// the variables set. It also returns the names of those variables, and what
// is wrong with the ones that cannot be read, which leave their settings as
// they were. The settings are checked once saved, not here.
func ImportSettings(getenv func(string) string) (settings.Settings, []string, error) {
	e := env{getenv: getenv}
	s := settings.Defaults()
	e.setString(&s.Telegram.Token, "TELEGRAM_USER_TOKEN")
	e.setString(&s.Telegram.ChatID, "TELEGRAM_CHAT_ID")
	e.setInt(&s.MaxOffsetSeconds, "SYNC_WINDOW_SIZE_SETTING")
	slices.Sort(e.found)
	return s.Normalized(), e.found, errors.Join(e.errs...)
}

// env reads variables and collects what is wrong with them.
type env struct {
	getenv func(string) string
	errs   []error
	// found names the variables read that were set.
	found []string
}

func (e *env) lookup(name string) (string, bool) {
	v := strings.TrimSpace(e.getenv(name))
	if v == "" {
		return "", false
	}
	e.found = append(e.found, name)
	return v, true
}

func (e *env) fail(name, value string, err error) {
	e.errs = append(e.errs, fmt.Errorf("%s=%q: %w", name, value, err))
}

func (e *env) string(name, def string) string {
	if v, ok := e.lookup(name); ok {
		return v
	}
	return def
}

func (e *env) setString(dst *string, name string) {
	if v, ok := e.lookup(name); ok {
		*dst = v
	}
}

func (e *env) setInt(dst *int, name string) {
	v, ok := e.lookup(name)
	if !ok {
		return
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		e.fail(name, v, errors.New("not an integer"))
		return
	}
	*dst = n
}

func (e *env) logLevel(name string, def slog.Level) slog.Level {
	v, ok := e.lookup(name)
	if !ok {
		return def
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(v)); err != nil {
		e.fail(name, v, errors.New("not one of debug, info, warn or error"))
	}
	return l
}
