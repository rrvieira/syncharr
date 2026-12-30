package settings

import (
	"maps"
	"slices"
	"testing"
	"time"
)

func TestDefaultsWork(t *testing.T) {
	cfg, err := Defaults().Config()
	if err != nil {
		t.Fatalf("Config() of the defaults: %v", err)
	}
	if cfg.Telegram != nil || cfg.MaxOffset != time.Minute {
		t.Errorf("Config() of the defaults = %+v", cfg)
	}
}

func TestConfig(t *testing.T) {
	s := Settings{
		Telegram:         Telegram{Token: " 123:abc ", ChatID: "-1001234", TopicID: "7", PageURL: "http://nas:6766/", OnlyFailures: true},
		MaxOffsetSeconds: 120,
	}
	cfg, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	want := TelegramConfig{Token: "123:abc", ChatID: -1001234, TopicID: 7, PageURL: "http://nas:6766", OnlyFailures: true}
	if cfg.Telegram == nil || *cfg.Telegram != want || cfg.MaxOffset != 2*time.Minute {
		t.Errorf("Config() = %+v, %+v", cfg, cfg.Telegram)
	}

	s.Telegram.DailySummary, s.Telegram.SummaryTime = true, "9:05"
	want.SummaryAt = "09:05"
	if cfg, err := s.Config(); err != nil || *cfg.Telegram != want {
		t.Errorf("Config() with a daily summary = %+v, %v", cfg.Telegram, err)
	}
}

func TestConfigProblems(t *testing.T) {
	tests := []struct {
		name string
		s    Settings
		want []string
	}{
		{"token without chat", Settings{Telegram: Telegram{Token: "t"}, MaxOffsetSeconds: 60}, []string{"telegram.chatId"}},
		{"chat without token", Settings{Telegram: Telegram{ChatID: "1"}, MaxOffsetSeconds: 60}, []string{"telegram.token"}},
		{"topic alone", Settings{Telegram: Telegram{TopicID: "3"}, MaxOffsetSeconds: 60}, []string{"telegram.chatId"}},
		{"bad values", Settings{Telegram: Telegram{Token: "t", ChatID: "me", TopicID: "-1", PageURL: "nas:6766"}, MaxOffsetSeconds: 1}, []string{"maxOffsetSeconds", "telegram.chatId", "telegram.pageUrl", "telegram.topicId"}},
		{"summary without a time", Settings{Telegram: Telegram{Token: "t", ChatID: "1", DailySummary: true}, MaxOffsetSeconds: 60}, []string{"telegram.summaryTime"}},
		{"summary at no time of day", Settings{Telegram: Telegram{Token: "t", ChatID: "1", DailySummary: true, SummaryTime: "25:00"}, MaxOffsetSeconds: 60}, []string{"telegram.summaryTime"}},
		{"too far", Settings{MaxOffsetSeconds: 601}, []string{"maxOffsetSeconds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.s.Config()
			problems, ok := AsProblems(err)
			if !ok {
				t.Fatalf("Config() error = %v, want Problems", err)
			}
			if got := slices.Sorted(maps.Keys(problems)); !slices.Equal(got, tt.want) {
				t.Errorf("problems = %v, want fields %v", problems, tt.want)
			}
		})
	}
}

func TestUpdateKeepsTheToken(t *testing.T) {
	saved := Settings{Telegram: Telegram{Token: "secret", ChatID: "1"}, MaxOffsetSeconds: 60}

	next, err := saved.Update(Settings{Telegram: Telegram{ChatID: "2"}, MaxOffsetSeconds: 90})
	if err != nil {
		t.Fatal(err)
	}
	if next.Telegram.Token != "secret" || next.Telegram.ChatID != "2" || next.MaxOffsetSeconds != 90 {
		t.Errorf("Update() = %+v", next)
	}

	if next.Telegram.SummaryTime != "09:00" {
		t.Errorf("Update() without a summary, nor a time for it = %+v, want the default time", next)
	}

	next, err = saved.Update(Settings{Telegram: Telegram{ChatID: "1", DailySummary: true, SummaryTime: "8:30"}, MaxOffsetSeconds: 60})
	if err != nil || next.Telegram.SummaryTime != "08:30" {
		t.Errorf("Update() with a summary at 8:30 = %+v, %v, want 08:30", next, err)
	}

	off, err := saved.Update(Settings{MaxOffsetSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	if off.Telegram.Token != "" {
		t.Errorf("Update() without a chat kept the token: %+v", off)
	}

	if _, err := saved.Update(Settings{Telegram: Telegram{ChatID: "x"}, MaxOffsetSeconds: 60}); err == nil {
		t.Error("Update() took an invalid chat")
	}
}

func TestRedacted(t *testing.T) {
	r, set := Settings{Telegram: Telegram{Token: "secret", ChatID: "1"}}.Redacted()
	if r.Telegram.Token != "" || !set["telegram.token"] || r.Telegram.ChatID != "1" {
		t.Errorf("Redacted() = %+v, %v", r, set)
	}
}
