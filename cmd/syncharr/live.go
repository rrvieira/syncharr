package main

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/rrvieira/syncharr/internal/config"
	"github.com/rrvieira/syncharr/internal/queue"
	"github.com/rrvieira/syncharr/internal/settings"
	"github.com/rrvieira/syncharr/internal/store"
	"github.com/rrvieira/syncharr/internal/summary"
	"github.com/rrvieira/syncharr/internal/telegram"
)

// live keeps the settings, and gives the queue and the daily summary what
// they configure whenever they change.
type live struct {
	store   *store.Store
	queue   *queue.Queue
	summary *summary.Summarizer
	http    *http.Client
	logger  *slog.Logger

	// mu serializes the changes of the settings.
	mu       sync.Mutex
	settings settings.Settings
}

// load puts the saved settings into effect. On the first start there are
// none: they are imported from the variables syncharr 1 was configured
// with, read with getenv, and saved.
func (l *live) load(ctx context.Context, getenv func(string) string) error {
	saved, found, err := l.store.Settings(ctx)
	if err != nil {
		return err
	}
	imported, names, importErr := config.ImportSettings(getenv)
	switch {
	case !found:
		if importErr != nil {
			l.logger.Warn("some variables could not be imported, their settings keep their defaults", "error", importErr)
		}
		if err := l.store.SaveSettings(ctx, imported); err != nil {
			return err
		}
		saved = imported
		l.logger.Info("settings saved, from now on they are changed on the web page", "imported", strings.Join(names, ","))
	case len(names) > 0:
		l.logger.Warn("these variables are ignored: the settings are changed on the web page", "variables", strings.Join(names, ","))
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.settings = saved
	if err := l.apply(saved); err != nil {
		problems, _ := settings.AsProblems(err)
		l.logger.Warn("the settings have problems, fix them on the web page: until then, syncs use the defaults and are told nowhere",
			"fields", strings.Join(slices.Sorted(maps.Keys(problems)), ","))
	}
	return nil
}

// apply gives the queue and the daily summary what s configures, unless s
// cannot be used. l.mu must be held.
func (l *live) apply(s settings.Settings) error {
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	qc := queue.Config{MaxOffset: cfg.MaxOffset}
	var sc summary.Config
	if t := cfg.Telegram; t != nil {
		client := telegram.New(t.Token, t.ChatID, t.TopicID, t.PageURL, l.http)
		if t.SummaryAt != "" {
			sc = summary.Config{Sender: client, At: t.SummaryAt, OnlyFailures: t.OnlyFailures}
		} else {
			qc.Notifier, qc.OnlyFailures = client, t.OnlyFailures
		}
	}
	l.queue.Configure(qc)
	l.summary.Configure(sc)
	return nil
}

// Settings returns the current settings.
func (l *live) Settings() settings.Settings {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settings
}

// UpdateSettings saves the settings changed to next, and puts them into
// effect.
func (l *live) UpdateSettings(ctx context.Context, next settings.Settings) (settings.Settings, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	updated, err := l.settings.Update(next)
	if err != nil {
		return settings.Settings{}, err
	}
	if err := l.store.SaveSettings(ctx, updated); err != nil {
		return settings.Settings{}, err
	}
	l.settings = updated
	if err := l.apply(updated); err != nil {
		// Update checked them already.
		return settings.Settings{}, err
	}
	l.logger.Info("settings changed")
	return updated, nil
}

// TestTelegram sends a test message as t says, with the saved bot token
// when t has none.
func (l *live) TestTelegram(ctx context.Context, t settings.Telegram) error {
	if strings.TrimSpace(t.Token) == "" {
		t.Token = l.Settings().Telegram.Token
	}
	// Only the Telegram settings are tested.
	s := settings.Defaults()
	s.Telegram = t
	cfg, err := s.Config()
	if err != nil {
		return err
	}
	if cfg.Telegram == nil {
		return settings.Problems{"telegram.token": "Required", "telegram.chatId": "Required"}
	}
	tc := cfg.Telegram
	return telegram.New(tc.Token, tc.ChatID, tc.TopicID, tc.PageURL, l.http).SendTest(ctx)
}
