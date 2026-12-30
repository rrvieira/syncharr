package config

import (
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/rrvieira/syncharr/internal/settings"
)

func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabasePath != "syncharr.db" || c.LogLevel != slog.LevelInfo || len(c.Warnings) != 0 {
		t.Errorf("Load() = %+v", c)
	}
}

func TestLoad(t *testing.T) {
	c, err := Load(envOf(map[string]string{
		"DATABASE_PATH": "/data/syncharr.db",
		"LOG_LEVEL":     "debug",
		"SYNC_TOOLS":    `["smacke/ffsubsync", "sc0ty/subsync"]`,
		"PUID":          "1027",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.DatabasePath != "/data/syncharr.db" || c.LogLevel != slog.LevelDebug {
		t.Errorf("Load() = %+v", c)
	}
	if len(c.Warnings) != 2 || !strings.HasPrefix(c.Warnings[0], "PUID ") || !strings.HasPrefix(c.Warnings[1], "SYNC_TOOLS ") {
		t.Errorf("Warnings = %q", c.Warnings)
	}
}

func TestLoadInvalid(t *testing.T) {
	_, err := Load(envOf(map[string]string{"LOG_LEVEL": "loud"}))
	if err == nil || !strings.Contains(err.Error(), "LOG_LEVEL") {
		t.Errorf("Load() error = %v", err)
	}
}

func TestImportSettings(t *testing.T) {
	s, names, err := ImportSettings(envOf(map[string]string{
		"TELEGRAM_USER_TOKEN":      " 123:abc ",
		"TELEGRAM_CHAT_ID":         "395669",
		"SYNC_WINDOW_SIZE_SETTING": "120",
		"SYNC_VERBOSE_SETTING":     "2",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := settings.Defaults()
	want.Telegram.Token, want.Telegram.ChatID, want.MaxOffsetSeconds = "123:abc", "395669", 120
	if s != want {
		t.Errorf("ImportSettings() = %+v, want %+v", s, want)
	}
	if !slices.Equal(names, []string{"SYNC_WINDOW_SIZE_SETTING", "TELEGRAM_CHAT_ID", "TELEGRAM_USER_TOKEN"}) {
		t.Errorf("names = %v", names)
	}
}

func TestImportSettingsUnreadable(t *testing.T) {
	s, _, err := ImportSettings(envOf(map[string]string{"SYNC_WINDOW_SIZE_SETTING": "two minutes"}))
	if err == nil {
		t.Error("ImportSettings() took a window size that is no number")
	}
	if s != settings.Defaults() {
		t.Errorf("ImportSettings() = %+v, want the defaults", s)
	}
}
