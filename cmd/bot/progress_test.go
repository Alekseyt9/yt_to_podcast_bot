package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestProgressParsing(t *testing.T) {
	if p, ok := downloadPercent("BOT_DOWNLOAD: 42.3%"); !ok || p != 42.3 {
		t.Fatalf("download: %v %v", p, ok)
	}
	for _, line := range []string{"noise", "BOT_DOWNLOAD:N/A", "BOT_DOWNLOAD:101%"} {
		if _, ok := downloadPercent(line); ok {
			t.Fatalf("accepted invalid progress %q", line)
		}
	}
	if p, ok := conversionPercent("out_time_us=5000000", 20*time.Second); !ok || p != 25 {
		t.Fatalf("conversion: %v %v", p, ok)
	}
	if p, ok := conversionPercent("out_time_us=21000000", 20*time.Second); !ok || p != 100 {
		t.Fatalf("unclamped conversion: %v %v", p, ok)
	}
	if _, ok := conversionPercent("out_time_us=N/A", 20*time.Second); ok {
		t.Fatal("accepted missing time")
	}
}

func TestProgressEditsSameMessageAndStops(t *testing.T) {
	type event struct{ method, id, text string }
	events := make(chan event, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		w.Header().Set("Content-Type", "application/json")
		if method == "getMe" {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"test"}}`))
			return
		}
		events <- event{method, r.Form.Get("message_id"), r.Form.Get("text")}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 23, "date": 1, "chat": map[string]any{"id": 7, "type": "private"}, "text": r.Form.Get("text")}})
	}))
	defer server.Close()
	bot, err := tgbotapi.NewBotAPIWithAPIEndpoint("test", server.URL+"/bot%s/%s")
	if err != nil {
		t.Fatal(err)
	}
	p, finish := startJobProgressWithInterval(bot, 7, 10*time.Millisecond)
	first := <-events
	if first.method != "sendMessage" {
		t.Fatal(first)
	}
	p.set("Конвертирую в MP3", 25)
	select {
	case e := <-events:
		if e.method != "editMessageText" || e.id != "23" || !strings.Contains(e.text, "25%") {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("missing periodic update")
	}
	finish("Готово")
	last := event{}
	for len(events) > 0 {
		last = <-events
	}
	if !strings.HasPrefix(last.text, "Готово") {
		t.Fatalf("missing final status: %+v", last)
	}
	select {
	case e := <-events:
		t.Fatalf("update after completion: %+v", e)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestDownloadMP3Live(t *testing.T) {
	url := os.Getenv("BOT_LIVE_URL")
	if url == "" {
		t.Skip("set BOT_LIVE_URL for a live downloader/converter check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cfg := config{ytdlpPath: os.Getenv("YTDLP_PATH"), downloadTimeout: 10 * time.Minute}
	p := &jobProgress{started: time.Now()}
	audio, cleanup, err := downloadMP3(ctx, cfg, url, p)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(audio)
	if err != nil || info.Size() == 0 {
		t.Fatalf("missing MP3: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(audio), "source.*")); len(matches) != 0 {
		t.Fatal("source was not cleaned up")
	}
	duration, err := probeDuration(ctx, cfg, audio)
	if err != nil || duration <= 0 {
		t.Fatalf("invalid MP3 duration: %v", err)
	}
	t.Logf("MP3: bytes=%d duration=%s progress=%s", info.Size(), duration, p.text())
	cleanup()
	if _, err := os.Stat(filepath.Dir(audio)); !os.IsNotExist(err) {
		t.Fatalf("work directory not cleaned up: %v", err)
	}
}
