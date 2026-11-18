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
	defaultTelegramPartMB        = 45
	defaultDownloadTimeout       = 30 * time.Minute
	defaultMaxConcurrentDownload = 2
	defaultQueueSize             = 100
)

var urlPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

type config struct {
	token                  string
	ytdlpPath              string
	ffmpegPath             string
	maxAudioBytes          int64
	telegramPartBytes      int64
	downloadTimeout        time.Duration
	maxConcurrentDownloads int
	queueSize              int
}

type downloadJob struct {
	message  *tgbotapi.Message
	videoURL string
}

type processingQueue struct {
	jobs    chan downloadJob
	mu      sync.Mutex
	waiting int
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
	queue := newProcessingQueue(cfg.queueSize)
	for workerID := 1; workerID <= cfg.maxConcurrentDownloads; workerID++ {
		go runWorker(workerID, bot, cfg, queue)
	}

	for update := range updates {
		message := update.Message
		if message == nil {
			message = update.ChannelPost
		}
		if message == nil {
			continue
		}

		if message.IsCommand() {
			handleCommand(bot, message)
			continue
		}

		videoURL, ok := extractYouTubeURL(message.Text)
		if !ok {
			sendText(bot, message.Chat.ID, "Пришлите ссылку на YouTube-видео.")
			continue
		}

		position, ok := queue.Enqueue(downloadJob{
			message:  message,
			videoURL: videoURL,
		})
		if !ok {
			sendText(bot, message.Chat.ID, "Очередь обработки заполнена. Попробуйте отправить ссылку позже.")
			continue
		}

		sendText(bot, message.Chat.ID, fmt.Sprintf("Добавлено в очередь. Позиция ожидания: %d.", position))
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

	telegramPartMB, err := envInt("TELEGRAM_PART_MB", defaultTelegramPartMB)
	if err != nil {
		return config{}, err
	}
	if telegramPartMB <= 0 {
		return config{}, errors.New("TELEGRAM_PART_MB must be positive")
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

	queueSize, err := envInt("QUEUE_SIZE", defaultQueueSize)
	if err != nil {
		return config{}, err
	}
	if queueSize <= 0 {
		return config{}, errors.New("QUEUE_SIZE must be positive")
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
		telegramPartBytes:      int64(telegramPartMB) * 1024 * 1024,
		downloadTimeout:        timeout,
		maxConcurrentDownloads: maxConcurrent,
		queueSize:              queueSize,
	}, nil
}

func newProcessingQueue(size int) *processingQueue {
	return &processingQueue{
		jobs: make(chan downloadJob, size),
	}
}

func (q *processingQueue) Enqueue(job downloadJob) (int, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.waiting >= cap(q.jobs) {
		return 0, false
	}

	q.waiting++
	position := q.waiting
	q.jobs <- job
	return position, true
}

func (q *processingQueue) Jobs() <-chan downloadJob {
	return q.jobs
}

func (q *processingQueue) MarkStarted() {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.waiting > 0 {
		q.waiting--
	}
}

func runWorker(workerID int, bot *tgbotapi.BotAPI, cfg config, queue *processingQueue) {
	for job := range queue.Jobs() {
		queue.MarkStarted()
		log.Printf("worker=%d started chat=%d url=%q", workerID, job.message.Chat.ID, job.videoURL)
		handleVideo(bot, cfg, job.message, job.videoURL)
	}
}

func defaultYTDLPPath() string {
	localPath := filepath.Join("tools", "yt-dlp", runtime.GOOS, "yt-dlp")
	if runtime.GOOS == "windows" {
		localPath += ".exe"
	}
	if fileExists(localPath) {
		absolutePath, err := filepath.Abs(localPath)
		if err != nil {
			return localPath
		}
		return absolutePath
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
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0111 != 0 {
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
	progress, finishProgress := startJobProgress(bot, message.Chat.ID)
	result := "Обработка завершилась с ошибкой"
	defer func() { finishProgress(result) }()
	stopChatAction := startChatActionLoop(bot, message.Chat.ID, "upload_audio")
	defer stopChatAction()

	ctx, cancel := context.WithTimeout(context.Background(), cfg.downloadTimeout)
	defer cancel()

	audioPath, cleanup, err := downloadMP3(ctx, cfg, videoURL, progress)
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
		sendText(bot, message.Chat.ID, fmt.Sprintf("MP3 получился слишком большим: %.1f МБ. Лимит обработки сейчас %.1f МБ.", bytesToMiB(info.Size()), bytesToMiB(cfg.maxAudioBytes)))
		return
	}

	if info.Size() <= cfg.telegramPartBytes {
		progress.set("Отправляю MP3 в Telegram", -1)
		if err := sendMP3ToChat(bot, message, audioPath, "Готово."); err != nil {
			log.Printf("send mp3 failed for chat=%d path=%q: %v", message.Chat.ID, audioPath, err)
			if isTooLargeTelegramError(err) {
				sendText(bot, message.Chat.ID, "Telegram отклонил файл из-за размера. Разбиваю MP3 на части.")
			} else {
				sendText(bot, message.Chat.ID, "MP3 создан, но Telegram не принял файл.")
				return
			}
		} else {
			result = "Готово. MP3 отправлен"
			return
		}
	} else {
		sendText(bot, message.Chat.ID, fmt.Sprintf("MP3 получился %.1f МБ. Разбиваю на части до %.1f МБ и загружаю по очереди.", bytesToMiB(info.Size()), bytesToMiB(cfg.telegramPartBytes)))
	}

	progress.set("Разбиваю MP3 на части", -1)
	parts, err := splitMP3(ctx, cfg, audioPath, info.Size())
	if err != nil {
		log.Printf("split mp3 failed for chat=%d path=%q: %v", message.Chat.ID, audioPath, err)
		sendText(bot, message.Chat.ID, "MP3 создан, но не удалось разбить его на части для Telegram.")
		return
	}

	for i, partPath := range parts {
		progress.set(fmt.Sprintf("Отправляю часть %d/%d в Telegram", i+1, len(parts)), -1)
		caption := fmt.Sprintf("Готово. Часть %d/%d.", i+1, len(parts))
		if err := sendMP3ToChat(bot, message, partPath, caption); err != nil {
			log.Printf("send mp3 part failed for chat=%d path=%q part=%d/%d: %v", message.Chat.ID, partPath, i+1, len(parts), err)
			sendText(bot, message.Chat.ID, fmt.Sprintf("Не удалось отправить часть %d/%d.", i+1, len(parts)))
			return
		}
	}
	result = fmt.Sprintf("Готово. Отправлено частей: %d", len(parts))
}

func downloadMP3(ctx context.Context, cfg config, videoURL string, progress *jobProgress) (string, func(), error) {
	workDir, err := os.MkdirTemp("", "yt-to-podcast-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(workDir); err != nil {
			log.Printf("cleanup failed for %q: %v", workDir, err)
		}
	}

	outputTemplate := filepath.Join(workDir, "source.%(ext)s")
	args := []string{
		"--no-playlist",
		"--newline", "--progress",
		"--progress-template", "download:BOT_DOWNLOAD:%(progress._percent_str)s",
		"--format", "bestaudio",
		"--output", outputTemplate,
	}

	if cfg.ffmpegPath != "" {
		args = append(args, "--ffmpeg-location", cfg.ffmpegPath)
	}
	args = append(args, videoURL)

	cmd := exec.CommandContext(ctx, cfg.ytdlpPath, args...)
	cmd.Dir = workDir
	err = runProgressCommand(cmd, func(line string) {
		if percent, ok := downloadPercent(line); ok {
			progress.set("Скачиваю аудио", percent)
		}
	})
	if ctx.Err() != nil {
		cleanup()
		return "", nil, fmt.Errorf("download timed out after %s", cfg.downloadTimeout)
	}
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("yt-dlp failed: %w", err)
	}

	matches, err := filepath.Glob(filepath.Join(workDir, "source.*"))
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if len(matches) != 1 {
		cleanup()
		return "", nil, errors.New("yt-dlp did not create a single audio file")
	}

	progress.set("Конвертирую в MP3", -1)
	duration, err := probeDuration(ctx, cfg, matches[0])
	if err != nil {
		cleanup()
		return "", nil, err
	}
	audioPath := filepath.Join(workDir, "audio.mp3")
	cmd = exec.CommandContext(ctx, ffmpegCommand(cfg), "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", matches[0], "-map", "0:a:0", "-vn", "-c:a", "libmp3lame", "-q:a", "0", "-progress", "pipe:1", "-nostats", audioPath)
	err = runProgressCommand(cmd, func(line string) {
		if percent, ok := conversionPercent(line, duration); ok {
			progress.set("Конвертирую в MP3", percent)
		}
	})
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("ffmpeg conversion failed: %w", err)
	}
	if err := os.Remove(matches[0]); err != nil {
		log.Printf("source cleanup failed: %v", err)
	}
	return audioPath, cleanup, nil
}

func splitMP3(ctx context.Context, cfg config, audioPath string, audioSize int64) ([]string, error) {
	duration, err := probeDuration(ctx, cfg, audioPath)
	if err != nil {
		return nil, err
	}

	segmentSeconds := int(duration.Seconds() * float64(cfg.telegramPartBytes) / float64(audioSize) * 0.85)
	if segmentSeconds < 30 {
		segmentSeconds = 30
	}

	partsDir := filepath.Join(filepath.Dir(audioPath), "parts")
	for attempt := 1; attempt <= 8; attempt++ {
		if err := os.RemoveAll(partsDir); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(partsDir, 0755); err != nil {
			return nil, err
		}

		outputPattern := filepath.Join(partsDir, "audio_part_%03d.mp3")
		args := []string{
			"-hide_banner",
			"-loglevel", "error",
			"-y",
			"-i", audioPath,
			"-map", "0:a:0",
			"-c", "copy",
			"-f", "segment",
			"-segment_time", strconv.Itoa(segmentSeconds),
			"-reset_timestamps", "1",
			outputPattern,
		}

		cmd := exec.CommandContext(ctx, ffmpegCommand(cfg), args...)
		output, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return nil, fmt.Errorf("split timed out: %w", ctx.Err())
		}
		if err != nil {
			return nil, fmt.Errorf("ffmpeg split failed: %w: %s", err, strings.TrimSpace(string(output)))
		}

		parts, err := filepath.Glob(filepath.Join(partsDir, "*.mp3"))
		if err != nil {
			return nil, err
		}
		if len(parts) == 0 {
			return nil, errors.New("ffmpeg did not create mp3 parts")
		}

		allFit := true
		for _, part := range parts {
			info, err := os.Stat(part)
			if err != nil {
				return nil, err
			}
			if info.Size() > cfg.telegramPartBytes {
				allFit = false
				break
			}
		}
		if allFit {
			return parts, nil
		}

		segmentSeconds = maxInt(10, segmentSeconds/2)
	}

	return nil, fmt.Errorf("could not split mp3 into parts under %.1f MiB", bytesToMiB(cfg.telegramPartBytes))
}

func probeDuration(ctx context.Context, cfg config, audioPath string) (time.Duration, error) {
	args := []string{
		"-v", "error",
		"-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1",
		audioPath,
	}

	cmd := exec.CommandContext(ctx, ffprobeCommand(cfg), args...)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return 0, fmt.Errorf("ffprobe timed out: %w", ctx.Err())
	}
	if err != nil {
		return 0, fmt.Errorf("ffprobe failed: %w: %s", err, strings.TrimSpace(string(output)))
	}

	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(output)), 64)
	if err != nil {
		return 0, fmt.Errorf("parse duration: %w", err)
	}
	if seconds <= 0 {
		return 0, errors.New("ffprobe returned non-positive duration")
	}

	return time.Duration(seconds * float64(time.Second)), nil
}

func ffmpegCommand(cfg config) string {
	if cfg.ffmpegPath != "" {
		return cfg.ffmpegPath
	}
	return "ffmpeg"
}

func ffprobeCommand(cfg config) string {
	if cfg.ffmpegPath == "" {
		return "ffprobe"
	}

	dir := filepath.Dir(cfg.ffmpegPath)
	name := "ffprobe"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidate := filepath.Join(dir, name)
	if fileExists(candidate) {
		return candidate
	}
	return "ffprobe"
}

func bytesToMiB(size int64) float64 {
	return float64(size) / 1024 / 1024
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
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

func isTooLargeTelegramError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "request entity too large")
}

func sendMP3ToChat(bot *tgbotapi.BotAPI, message *tgbotapi.Message, audioPath string, caption string) error {
	title := strings.TrimSuffix(filepath.Base(audioPath), filepath.Ext(audioPath))

	audio := tgbotapi.NewAudio(message.Chat.ID, tgbotapi.FilePath(audioPath))
	if !message.Chat.IsChannel() {
		audio.ReplyToMessageID = message.MessageID
	}
	audio.Title = title
	audio.Caption = caption

	if _, err := bot.Send(audio); err == nil {
		return nil
	} else {
		log.Printf("send audio failed for chat=%d path=%q: %v", message.Chat.ID, audioPath, err)
		if isTooLargeTelegramError(err) {
			return err
		}
	}

	document := tgbotapi.NewDocument(message.Chat.ID, tgbotapi.FilePath(audioPath))
	if !message.Chat.IsChannel() {
		document.ReplyToMessageID = message.MessageID
	}
	document.Caption = caption

	if _, err := bot.Send(document); err != nil {
		return err
	}
	return nil
}
