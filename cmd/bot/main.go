package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/joho/godotenv"
	"github.com/syakter/go-chuu/internal/buildinfo"
	"github.com/syakter/go-chuu/internal/cache"
	"github.com/syakter/go-chuu/internal/charts"
	"github.com/syakter/go-chuu/internal/commands"
	"github.com/syakter/go-chuu/internal/config"
	"github.com/syakter/go-chuu/internal/lastfm"
	"github.com/syakter/go-chuu/internal/listenbrainz"
	"github.com/syakter/go-chuu/internal/logger"
	"github.com/syakter/go-chuu/internal/music"
	"github.com/syakter/go-chuu/internal/ollama"
	"github.com/syakter/go-chuu/internal/slack"
	"github.com/syakter/go-chuu/internal/spotify"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Load .env from the same directory as the binary so systemd services work
	// regardless of their WorkingDirectory setting.
	envPath := ".env"
	if exe, err := os.Executable(); err == nil {
		envPath = filepath.Join(filepath.Dir(exe), ".env")
	}
	if err := godotenv.Load(envPath); err != nil && !os.IsNotExist(err) {
		fmt.Printf("Warning: error loading .env file: %v\n", err)
	}

	// Try loading with embedded keys first, fallback to regular loading
	cfg, err := config.LoadEmbedded()
	if err != nil {
		// If embedded loading fails, try regular loading for backwards compatibility
		cfg, err = config.Load()
	}
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	// Setup logging; logRing also keeps recent lines for the !logs command
	logRing := logger.NewRing(500)
	logger := logger.New(logger.Config{
		Format: logger.ParseFormat(cfg.GetLogFormat()),
		Level:  cfg.GetLogLevel(),
		Output: io.MultiWriter(os.Stdout, logRing),
	})
	slog.SetDefault(logger)

	// Log build information at startup
	buildInfo := buildinfo.Get()
	logger.Info("Starting go-chuu bot",
		"version", buildInfo.Version,
		"git_commit", buildInfo.GitCommit,
		"git_branch", buildInfo.GitBranch,
		"build_time", buildInfo.BuildTime,
		"go_version", buildInfo.GoVersion,
		"go_os", buildInfo.GoOS,
		"go_arch", buildInfo.GoArch,
		"log_level", cfg.LogLevel)

	// Create cache
	var botCache cache.Cache
	if cfg.CacheEnabled {
		botCache = cache.NewInMemoryCache(1000) // Max 1000 entries
		logger.Info("Cache enabled", "max_entries", 1000, "ttl", cfg.CacheTTL)
	} else {
		botCache = cache.NewInMemoryCache(0) // Disabled cache
		logger.Info("Cache disabled")
	}

	// Create the music provider and the chart generator that reads albums from it.
	tempDir := filepath.Join(os.TempDir(), "go-chuu-charts")
	var provider music.Provider
	var chartGen *charts.Generator
	switch cfg.MusicProvider {
	case config.ProviderListenBrainz:
		lbClient := listenbrainz.NewClient(cfg, botCache, logger)
		provider = lbClient
		chartGen = charts.NewGeneratorFromSource(logger, tempDir, lbClient)
	default:
		lastfmClient := lastfm.NewClient(cfg, botCache, logger)
		provider = lastfmClient
		chartGen = charts.NewGenerator(logger, tempDir, lastfmClient)
	}
	if err := chartGen.EnsureTempDir(); err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	logger.Info("Music provider selected", "provider", cfg.MusicProvider)

	// Create Ollama client (optional — only if OLLAMA_URL is set)
	var ollamaClient *ollama.Client
	if cfg.OllamaURL != "" {
		ollamaClient = ollama.NewClient(cfg.OllamaURL, cfg.OllamaModel, logger)
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := ollamaClient.Ping(pingCtx); err != nil {
			logger.Warn("Ollama unreachable — AI features disabled", "url", cfg.OllamaURL, "error", err)
			ollamaClient = nil
		} else {
			logger.Info("Ollama connected — AI features enabled", "url", cfg.OllamaURL, "model", cfg.OllamaModel)
		}
		pingCancel()
	} else {
		logger.Info("Ollama not configured — AI features disabled (set OLLAMA_URL to enable)")
	}

	// Create command parser
	parser := commands.NewParser(cfg.Users)

	// Create Slack handler
	slackHandler := slack.NewHandler(cfg, provider, chartGen, parser, logger, ollamaClient, logRing)

	// Optional: read linked users' now playing straight from Spotify.
	if cfg.SpotifyEnabled() {
		sp := spotify.New(cfg.SpotifyClientID, cfg.SpotifyClientSecret, cfg.SpotifyRedirectURI,
			filepath.Join(filepath.Dir(envPath), "spotify-tokens.json"), logger)
		if err := sp.Load(); err != nil {
			logger.Warn("Couldn't load Spotify tokens", "error", err)
		}
		slackHandler.SetSpotify(sp)
		logger.Info("Spotify now playing enabled", "linked", len(sp.Linked()))
	}

	// Setup graceful shutdown
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// With ListenBrainz, keep every user's full listen history counted in the background, saved
	// next to the binary so a restart resumes where it left off.
	if lbClient, ok := provider.(*listenbrainz.Client); ok {
		lbClient.StartIndex(ctx, filepath.Join(filepath.Dir(envPath), "listenbrainz-index.json.gz"))
	}

	// Handle shutdown signals
	sigChan := make(chan os.Signal, 1)
	// Use os.Interrupt for cross-platform compatibility (Ctrl+C on Windows, SIGINT on Unix)
	// Note: SIGTERM is not available on Windows, so we avoid it for better portability
	signal.Notify(sigChan, os.Interrupt)

	go func() {
		sig := <-sigChan
		logger.Info("Received shutdown signal", "signal", sig)
		cancel()
	}()

	// Start the bot
	errorChan := make(chan error, 1)
	go func() {
		if err := slackHandler.Start(ctx); err != nil {
			errorChan <- fmt.Errorf("slack handler error: %w", err)
		}
	}()

	// Wait for shutdown or error
	select {
	case err := <-errorChan:
		logger.Error("Bot stopped with error", "error", err)
		return err
	case <-ctx.Done():
		logger.Info("Bot shutting down gracefully")

		// Give components time to shutdown
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer shutdownCancel()

		// Wait for shutdown or timeout
		select {
		case <-shutdownCtx.Done():
			logger.Warn("Shutdown timeout exceeded")
		case <-time.After(100 * time.Millisecond):
			// Small delay to allow final operations
		}

		logger.Info("Bot shutdown complete")
		return nil
	}
}
