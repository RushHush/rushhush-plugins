package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/bot"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/loopback"
	"github.com/RushHush/rushhush-plugins/sources/rushhush.music-bot/internal/security"
)

type ipcCommand struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	ChannelID string `json:"channelId"`
	Sender    string `json:"sender,omitempty"`
	Text      string `json:"text"`
}

type ipcMessage struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	ChannelID string `json:"channelId,omitempty"`
	Kind      string `json:"kind,omitempty"`
	OK        bool   `json:"ok"`
	Text      string `json:"text,omitempty"`
	Error     string `json:"error,omitempty"`
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envInt64OrDefault(key string, fallback int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return fallback
	}
	return n
}

func main() {
	bridgeURL := flag.String("bridge-url", envOrDefault("RUSHHUSH_LOOPBACK_URL", ""), "LoopbackMediaBridge HTTP URL (strictly http://127.0.0.1:<port>)")
	bridgeToken := flag.String("bridge-token", envOrDefault("RUSHHUSH_LOOPBACK_TOKEN", ""), "LoopbackMediaBridge bearer token")
	defaultChannel := flag.String("channel-id", envOrDefault("RUSHHUSH_CHANNEL_ID", ""), "Default voice channel ID for commands omitting channelId")
	sourceUserID := flag.String("source-user-id", envOrDefault("RUSHHUSH_SOURCE_USER_ID", bot.DefaultSourceUserID), "Virtual SFU bot source user ID (bot:<id>)")
	maxSessions := flag.Int("max-sessions", envIntOrDefault("RUSHHUSH_MAX_SESSIONS", bot.DefaultMaxSessions), "Maximum concurrent active voice channels")
	maxFileBytes := flag.Int64("max-file-bytes", envInt64OrDefault("RUSHHUSH_MAX_FILE_BYTES", security.DefaultMaxDownloadBytes), "Maximum remote download or local file size in bytes")
	heartbeatInterval := flag.Duration("heartbeat-interval", loopback.DefaultHeartbeatInterval, "Loopback session heartbeat interval")
	allowLocalDir := flag.String("allow-local-dir", envOrDefault("RUSHHUSH_ALLOW_LOCAL_DIRS", ""), "Comma-separated whitelist of directories allowed for local /play paths")
	ffmpegPath := flag.String("ffmpeg-path", envOrDefault("RUSHHUSH_FFMPEG_PATH", ""), "Optional path to ffmpeg executable for non-Opus transcoding")
	interactive := flag.Bool("interactive", false, "Accept plain slash-command lines on stdin instead of JSONL")
	flag.Parse()

	if *bridgeURL == "" || *bridgeToken == "" {
		fmt.Fprintln(os.Stderr, "error: --bridge-url and --bridge-token (or RUSHHUSH_LOOPBACK_URL / RUSHHUSH_LOOPBACK_TOKEN) are required")
		os.Exit(2)
	}

	client, err := loopback.NewClient(*bridgeURL, *bridgeToken)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: init loopback client: %v\n", err)
		os.Exit(2)
	}
	defer client.Close()

	var allowedDirs []string
	for _, d := range strings.Split(*allowLocalDir, ",") {
		if t := strings.TrimSpace(d); t != "" {
			allowedDirs = append(allowedDirs, t)
		}
	}

	var outMu sync.Mutex
	enc := json.NewEncoder(os.Stdout)
	writeMsg := func(m ipcMessage) {
		outMu.Lock()
		defer outMu.Unlock()
		_ = enc.Encode(m)
	}

	engine, err := bot.NewEngine(bot.Config{
		Bridge:            client,
		SourceUserID:      *sourceUserID,
		MaxSessions:       *maxSessions,
		MaxFileBytes:      *maxFileBytes,
		AllowedLocalDirs:  allowedDirs,
		FFmpegPath:        *ffmpegPath,
		HeartbeatInterval: *heartbeatInterval,
		OnEvent: func(ev bot.Event) {
			writeMsg(ipcMessage{
				Type:      "event",
				ChannelID: ev.ChannelID,
				Kind:      ev.Kind,
				OK:        ev.Kind != "error",
				Text:      ev.Message,
			})
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: init music bot engine: %v\n", err)
		os.Exit(2)
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	healthCtx, healthCancel := context.WithTimeout(ctx, loopback.DefaultHTTPTimeout)
	if _, err := client.Health(healthCtx); err != nil {
		healthCancel()
		fmt.Fprintf(os.Stderr, "error: bridge health check failed: %v\n", err)
		os.Exit(1)
	}
	healthCancel()

	writeMsg(ipcMessage{
		Type: "event",
		Kind: "ready",
		OK:   true,
		Text: "rushhush.music-bot ready",
	})

	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Buffer(make([]byte, 4096), 64*1024)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			engine.Close(shutdownCtx)
			cancel()
			return
		case line, ok := <-lines:
			if !ok {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				engine.Close(shutdownCtx)
				cancel()
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}

			var cmd ipcCommand
			if *interactive && strings.HasPrefix(line, "/") {
				cmd = ipcCommand{
					Type:      "command",
					ChannelID: *defaultChannel,
					Text:      line,
				}
			} else {
				if err := json.Unmarshal([]byte(line), &cmd); err != nil {
					writeMsg(ipcMessage{Type: "reply", OK: false, Error: fmt.Sprintf("invalid command JSON: %v", err)})
					continue
				}
				if cmd.ChannelID == "" {
					cmd.ChannelID = *defaultChannel
				}
			}

			reply, err := engine.HandleCommand(ctx, cmd.ChannelID, cmd.Sender, cmd.Text)
			if err != nil {
				writeMsg(ipcMessage{
					Type:      "reply",
					ID:        cmd.ID,
					ChannelID: cmd.ChannelID,
					OK:        false,
					Error:     err.Error(),
				})
				continue
			}
			writeMsg(ipcMessage{
				Type:      "reply",
				ID:        cmd.ID,
				ChannelID: cmd.ChannelID,
				OK:        true,
				Text:      reply,
			})
		}
	}
}
