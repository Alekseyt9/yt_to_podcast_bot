package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const (
	defaultMaxAudioMB            = 49
	defaultDownloadTimeout       = 30 * time.Minute
	defaultMaxConcurrentDownload = 2
)

var urlPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

type config struct {
	token                  string
	ytdlpPath              string
	ffmpegPath             string
	maxAudioBytes          int64
	downloadTimeout        time.Duration
	maxConcurrentDownloads int
}

func main() {
	if err := loadDotEnv(".env"); err != nil {
		log.Printf("could not load .env: %v", err)
	}

	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}

	if err := checkBinary(cfg.ytdlpPath); err != nil {
		log.Fatalf("yt-dlp is not available: %v", err)
	}
	if cfg.ffmpegPath != "" {
		if err := checkBinary(cfg.ffmpegPath); err != nil {
			log.Fatalf("ffmpeg is not available: %v", err)
		}
	} else if err := checkBinary("ffmpeg"); err != nil {
		log.Fatalf("ffmpeg is not available in PATH: %v", err)
	}

	bot, err := tgbotapi.NewBotAPI(cfg.token)
	if err != nil {
		log.Fatal(err)
	}

	log.Printf("bot authorized as @%s", bot.Self.UserName)

	updates := bot.GetUpdatesChan(tgbotapi.NewUpdate(0))
	downloads := make(chan struct{}, cfg.maxConcurrentDownloads)

	for update := range updates {
		if update.Message == nil {
			continue
		}

		message := update.Message
		if message.IsCommand() {
			handleCommand(bot, message)
			continue
		}

		videoURL, ok := extractYouTubeURL(message.Text)
		if !ok {
			sendText(bot, message.Chat.ID, "Пришлите ссылку на YouTube-видео.")
			continue
		}

		downloads <- struct{}{}
		go func(message *tgbotapi.Message, videoURL string) {
			defer func() { <-downloads }()
			handleVideo(bot, cfg, message, videoURL)
		}(message, videoURL)
	}
}

func loadConfig() (config, error) {
	token := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	if token == "" {
		return config{}, errors.New("TELEGRAM_BOT_TOKEN is required")
	}

	maxAudioMB, err := envInt("MAX_AUDIO_MB", defaultMaxAudioMB)
	if err != nil {
		return config{}, err
	}
	if maxAudioMB <= 0 {
		return config{}, errors.New("MAX_AUDIO_MB must be positive")
	}

	timeout, err := envDuration("DOWNLOAD_TIMEOUT", defaultDownloadTimeout)
	if err != nil {
		return config{}, err
	}

	maxConcurrent, err := envInt("MAX_CONCURRENT_DOWNLOADS", defaultMaxConcurrentDownload)
	if err != nil {
		return config{}, err
	}
	if maxConcurrent <= 0 {
		return config{}, errors.New("MAX_CONCURRENT_DOWNLOADS must be positive")
	}

	ytdlpPath := strings.TrimSpace(os.Getenv("YTDLP_PATH"))
	if ytdlpPath == "" {
		ytdlpPath = defaultYTDLPPath()
	}

	return config{
		token:                  token,
		ytdlpPath:              ytdlpPath,
		ffmpegPath:             strings.TrimSpace(os.Getenv("FFMPEG_PATH")),
		maxAudioBytes:          int64(maxAudioMB) * 1024 * 1024,
		downloadTimeout:        timeout,
		maxConcurrentDownloads: maxConcurrent,
	}, nil
}

func defaultYTDLPPath() string {
	localPath := filepath.Join("tools", "yt-dlp", runtime.GOOS, "yt-dlp")
	if runtime.GOOS == "windows" {
		localPath += ".exe"
	}
	if fileExists(localPath) {
		return localPath
	}
	return "yt-dlp"
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func loadDotEnv(path string) error {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)
		if key == "" {
			continue
		}
		if _, exists := os.LookupEnv(key); !exists {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}

	return scanner.Err()
}

func envInt(name string, fallback int) (int, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", name, err)
	}
	return parsed, nil
}

func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration like 30m or 1h: %w", name, err)
	}
	return parsed, nil
}

func checkBinary(name string) error {
	if filepath.IsAbs(name) {
		info, err := os.Stat(name)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return fmt.Errorf("%s is a directory", name)
		}
		return ensureExecutable(name)
	}
	if fileExists(name) {
		return ensureExecutable(name)
	}
	_, err := exec.LookPath(name)
	return err
}

func ensureExecutable(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	return os.Chmod(path, 0755)
}

func handleCommand(bot *tgbotapi.BotAPI, message *tgbotapi.Message) {
	switch message.Command() {
	case "start", "help":
		sendText(bot, message.Chat.ID, "Пришлите ссылку на YouTube-видео, а я верну MP3-аудиодорожку.")
	default:
		sendText(bot, message.Chat.ID, "Неизвестная команда. Пришлите ссылку на YouTube-видео.")
	}
}

func handleVideo(bot *tgbotapi.BotAPI, cfg config, message *tgbotapi.Message, videoURL string) {
	sendText(bot, message.Chat.ID, "Скачиваю и конвертирую аудио в MP3. Это может занять несколько минут.")
	stopChatAction := startChatActionLoop(bot, message.Chat.ID, "upload_audio")
	defer stopChatAction()

	ctx, cancel := context.WithTimeout(context.Background(), cfg.downloadTimeout)
	defer cancel()

	audioPath, cleanup, err := downloadMP3(ctx, cfg, videoURL)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		log.Printf("download failed for chat=%d url=%q: %v", message.Chat.ID, videoURL, err)
		sendText(bot, message.Chat.ID, "Не удалось скачать аудио. Проверьте ссылку или попробуйте другой ролик.")
		return
	}

	info, err := os.Stat(audioPath)
	if err != nil {
		log.Printf("stat failed for %q: %v", audioPath, err)
		sendText(bot, message.Chat.ID, "MP3 создан, но не удалось прочитать файл перед отправкой.")
		return
	}
	if info.Size() > cfg.maxAudioBytes {
		sendText(bot, message.Chat.ID, fmt.Sprintf("MP3 получился слишком большим: %.1f МБ. Лимит сейчас %.1f МБ.", float64(info.Size())/1024/1024, float64(cfg.maxAudioBytes)/1024/1024))
		return
	}

	if err := sendMP3ToChat(bot, message, audioPath); err != nil {
		log.Printf("send mp3 failed for chat=%d path=%q: %v", message.Chat.ID, audioPath, err)
		sendText(bot, message.Chat.ID, "MP3 создан, но Telegram не принял файл.")
	}
}

func downloadMP3(ctx context.Context, cfg config, videoURL string) (string, func(), error) {
	workDir, err := os.MkdirTemp("", "yt-to-podcast-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(workDir); err != nil {
			log.Printf("cleanup failed for %q: %v", workDir, err)
		}
	}

	outputTemplate := filepath.Join(workDir, "audio.%(ext)s")
	args := []string{
		"--no-playlist",
		"--no-progress",
		"--extract-audio",
		"--audio-format", "mp3",
		"--audio-quality", "0",
		"--output", outputTemplate,
	}

	if cfg.ffmpegPath != "" {
		args = append(args, "--ffmpeg-location", cfg.ffmpegPath)
	}
	args = append(args, videoURL)

	cmd := exec.CommandContext(ctx, cfg.ytdlpPath, args...)
	cmd.Dir = workDir
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		cleanup()
		return "", nil, fmt.Errorf("download timed out after %s", cfg.downloadTimeout)
	}
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("yt-dlp failed: %w: %s", err, strings.TrimSpace(string(output)))
	}

	matches, err := filepath.Glob(filepath.Join(workDir, "*.mp3"))
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if len(matches) == 0 {
		cleanup()
		return "", nil, errors.New("yt-dlp did not create an mp3 file")
	}

	return matches[0], cleanup, nil
}

func extractYouTubeURL(text string) (string, bool) {
	for _, candidate := range urlPattern.FindAllString(text, -1) {
		candidate = strings.TrimRight(candidate, ".,);]")
		parsed, err := url.Parse(candidate)
		if err != nil {
			continue
		}
		host := strings.ToLower(parsed.Hostname())
		if host == "youtu.be" || host == "youtube.com" || strings.HasSuffix(host, ".youtube.com") {
			return candidate, true
		}
	}
	return "", false
}

func sendText(bot *tgbotapi.BotAPI, chatID int64, text string) {
	msg := tgbotapi.NewMessage(chatID, text)
	if _, err := bot.Send(msg); err != nil {
		log.Printf("send message failed for chat=%d: %v", chatID, err)
	}
}

func sendChatAction(bot *tgbotapi.BotAPI, chatID int64, action string) {
	if _, err := bot.Request(tgbotapi.NewChatAction(chatID, action)); err != nil {
		log.Printf("send chat action failed for chat=%d: %v", chatID, err)
	}
}

func startChatActionLoop(bot *tgbotapi.BotAPI, chatID int64, action string) func() {
	stop := make(chan struct{})
	var once sync.Once

	sendChatAction(bot, chatID, action)
	go func() {
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				sendChatAction(bot, chatID, action)
			case <-stop:
				return
			}
		}
	}()

	return func() {
		once.Do(func() {
			close(stop)
		})
	}
}

func sendMP3ToChat(bot *tgbotapi.BotAPI, message *tgbotapi.Message, audioPath string) error {
	title := strings.TrimSuffix(filepath.Base(audioPath), filepath.Ext(audioPath))

	audio := tgbotapi.NewAudio(message.Chat.ID, tgbotapi.FilePath(audioPath))
	audio.ReplyToMessageID = message.MessageID
	audio.Title = title
	audio.Caption = "Готово."

	if _, err := bot.Send(audio); err == nil {
		return nil
	} else {
		log.Printf("send audio failed for chat=%d path=%q: %v", message.Chat.ID, audioPath, err)
	}

	document := tgbotapi.NewDocument(message.Chat.ID, tgbotapi.FilePath(audioPath))
	document.ReplyToMessageID = message.MessageID
	document.Caption = "Готово. Telegram не принял MP3 как audio, отправляю файлом."

	if _, err := bot.Send(document); err != nil {
		return err
	}
	return nil
}
