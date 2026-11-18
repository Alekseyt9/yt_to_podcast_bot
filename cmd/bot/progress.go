package main

import (
	"bufio"
	"bytes"
	"fmt"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

type jobProgress struct {
	mu      sync.Mutex
	stage   string
	percent float64
	started time.Time
}

func (p *jobProgress) set(stage string, percent float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stage, p.percent = stage, percent
}

func (p *jobProgress) text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	stage := p.stage
	if p.percent >= 0 {
		stage += fmt.Sprintf(": %.0f%%", p.percent)
	}
	return fmt.Sprintf("%s\nПрошло: %s", stage, time.Since(p.started).Round(time.Second))
}

func startJobProgress(bot *tgbotapi.BotAPI, chatID int64) (*jobProgress, func(string)) {
	return startJobProgressWithInterval(bot, chatID, time.Minute)
}

func startJobProgressWithInterval(bot *tgbotapi.BotAPI, chatID int64, interval time.Duration) (*jobProgress, func(string)) {
	p := &jobProgress{stage: "Скачиваю аудио", percent: -1, started: time.Now()}
	messageID := 0
	publish := func(text string) {
		if messageID == 0 {
			message, err := bot.Send(tgbotapi.NewMessage(chatID, text))
			if err == nil {
				messageID = message.MessageID
			} else {
				log.Printf("progress message failed: %v", err)
			}
			return
		}
		if _, err := bot.Send(tgbotapi.NewEditMessageText(chatID, messageID, text)); err != nil {
			log.Printf("progress update failed: %v", err)
		}
	}
	publish(p.text())
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				publish(p.text())
			}
		}
	}()
	return p, func(result string) {
		close(stop)
		<-done
		p.set(result, -1)
		publish(p.text())
	}
}

// Read stdout continuously so progress cannot fill the child process pipe.
func runProgressCommand(cmd *exec.Cmd, onLine func(string)) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	for scanner.Scan() {
		onLine(scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func downloadPercent(line string) (float64, bool) {
	value, ok := strings.CutPrefix(line, "BOT_DOWNLOAD:")
	if !ok {
		return 0, false
	}
	percent, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(value), "%"), 64)
	return percent, err == nil && percent >= 0 && percent <= 100
}

func conversionPercent(line string, duration time.Duration) (float64, bool) {
	value, ok := strings.CutPrefix(line, "out_time_us=")
	if !ok || duration <= 0 {
		return 0, false
	}
	micros, err := strconv.ParseFloat(value, 64)
	if err != nil || micros < 0 {
		return 0, false
	}
	return min(100, micros/float64(duration/time.Microsecond)*100), true
}
