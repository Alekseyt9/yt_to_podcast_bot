# YouTube to Telegram MP3 Bot

Telegram-бот на Go: отправляете ссылку на YouTube-видео, бот скачивает аудиодорожку через `yt-dlp`, конвертирует в MP3 через `ffmpeg` и возвращает файл в чат.

## Требования

- Go 1.26+
- `yt-dlp` уже лежит локально в `tools/yt-dlp/windows/yt-dlp.exe` и `tools/yt-dlp/linux/yt-dlp`
- `ffmpeg`
- Telegram bot token от [@BotFather](https://t.me/BotFather)

## Установка зависимостей

`yt-dlp` уже скачан в папку проекта. Если хотите использовать системный `yt-dlp`, можно поставить его отдельно.

Windows через Scoop:

```powershell
scoop install yt-dlp ffmpeg
```

Или задайте путь к бинарникам через `YTDLP_PATH` и `FFMPEG_PATH`.

## Запуск

```powershell
copy .env.example .env
# Отредактируйте TELEGRAM_BOT_TOKEN в .env
go run ./cmd/bot
```

Переменные окружения:

- `TELEGRAM_BOT_TOKEN` - обязательный токен Telegram-бота.
- `YTDLP_PATH` - путь к `yt-dlp`, по умолчанию локальный бинарник из `tools/yt-dlp/<platform>/`, затем `yt-dlp` из PATH.
- `FFMPEG_PATH` - путь к `ffmpeg`, опционально.
- `MAX_AUDIO_MB` - максимальный размер MP3 для обработки, по умолчанию `49`.
- `TELEGRAM_PART_MB` - максимальный размер одной отправляемой части MP3, по умолчанию `45`.
- `DOWNLOAD_TIMEOUT` - таймаут обработки одного видео, по умолчанию `30m`.
- `MAX_CONCURRENT_DOWNLOADS` - сколько загрузок обрабатывать параллельно, по умолчанию `2`.
- `QUEUE_SIZE` - сколько задач может ждать обработки в очереди, по умолчанию `100`.

## Сборка

```powershell
go build -o bin\yt-to-podcast-bot.exe ./cmd/bot
```

## Использование

Отправьте боту ссылку вида:

- `https://www.youtube.com/watch?v=...`
- `https://youtu.be/...`
- `https://www.youtube.com/shorts/...`

Бот берёт аудио дорожку по умолчанию из ролика. Плейлисты намеренно отключены: одна ссылка равна одному MP3. Если MP3 слишком большой для Telegram, бот разбивает его через `ffmpeg` и отправляет частями.

Задачи обрабатываются через очередь. `MAX_CONCURRENT_DOWNLOADS` задаёт количество одновременных обработчиков, `QUEUE_SIZE` ограничивает число ожидающих ссылок.
