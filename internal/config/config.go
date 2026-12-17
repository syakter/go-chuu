package config

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all application configuration
type Config struct {
	// Slack configuration
	SlackBotToken  string `json:"-"` // Hide from JSON serialization for security
	SlackAppToken  string `json:"-"`
	SlackChannelID string `json:"slack_channel_id"`

	// MusicProvider selects where listening data comes from: ProviderLastFM or ProviderListenBrainz
	MusicProvider string `json:"music_provider"`

	// Last.fm configuration (required when MusicProvider is lastfm)
	LastFMAPIKey    string `json:"-"`
	LastFMAPISecret string `json:"-"`

	// ListenBrainz configuration (optional user token; reads work without one)
	ListenBrainzToken string `json:"-"`

	// Spotify app credentials (optional): with them, !np asks Spotify directly for users who have
	// linked their account with !spotify, instead of waiting for ListenBrainz's import.
	SpotifyClientID     string `json:"-"`
	SpotifyClientSecret string `json:"-"`
	SpotifyRedirectURI  string `json:"spotify_redirect_uri"`

	// Application configuration
	Users           []string      `json:"users"`
	LogLevel        string        `json:"log_level"`
	LogFormat       string        `json:"log_format"`
	Port            int           `json:"port"`
	ShutdownTimeout time.Duration `json:"shutdown_timeout"`

	// Performance configuration
	MaxConcurrentRequests int           `json:"max_concurrent_requests"`
	CacheEnabled          bool          `json:"cache_enabled"`
	CacheTTL              time.Duration `json:"cache_ttl"`
	RequestTimeout        time.Duration `json:"request_timeout"`

	// Ollama configuration (optional)
	OllamaURL   string `json:"ollama_url"`   // e.g. http://192.168.1.x:11434; empty = disabled
	OllamaModel string `json:"ollama_model"` // e.g. llama3.2

	// Recap scheduling (optional)
	RecapSchedule string `json:"recap_schedule"` // "weekly", "monthly", or "" (disabled)
	RecapWeekday  int    `json:"recap_weekday"`  // 0=Sunday … 6=Saturday (default 1=Monday)
	RecapHour     int    `json:"recap_hour"`     // 0–23, hour of day to post (default 9)
}

// DefaultSpotifyRedirectURI is where Spotify sends people after they approve the bot. Nothing
// listens there: the page fails to load and they paste its address back with !spotify. Spotify
// allows plain HTTP only on a loopback IP with a port.
const DefaultSpotifyRedirectURI = "http://127.0.0.1:8888/callback"

// SpotifyEnabled reports whether Spotify app credentials are configured.
func (c *Config) SpotifyEnabled() bool {
	return c.SpotifyClientID != "" && c.SpotifyClientSecret != ""
}

// Music providers accepted in MUSIC_PROVIDER
const (
	ProviderLastFM       = "lastfm"
	ProviderListenBrainz = "listenbrainz"
)

// DefaultUsers represents the default user group
var DefaultUsers = []string{
	"Codeine_turtle", "odesmut", "dudeactually",
	"z47Breezo", "itsalmostdry",
	"v0__", "Hirammj", "FrozenWaterz", "Silkmoney",
	"Mo98t", "BTGKM9_Redd", "colbster411", "FaRiddim", "Vadermaulkylo",
	"Schwarrtz", "Xutros", "Billy-Shakes", "maloboosie", "icy_twat", "junkiesRpeople", "rumnitty", "tak08820",
	"gagieboy", "Homiealmaya", "bigedf", "Middtown",
}

// Load loads configuration from environment variables
func Load() (*Config, error) {
	config := &Config{
		// Set defaults
		Users:                 DefaultUsers,
		LogLevel:              getEnv("LOG_LEVEL", "debug"),
		LogFormat:             getEnv("LOG_FORMAT", "pretty"),
		Port:                  getEnvInt("PORT", 8080),
		ShutdownTimeout:       getEnvDuration("SHUTDOWN_TIMEOUT", "30s"),
		MaxConcurrentRequests: getEnvInt("MAX_CONCURRENT_REQUESTS", 10),
		CacheEnabled:          getEnvBool("CACHE_ENABLED", true),
		CacheTTL:              getEnvDuration("CACHE_TTL", "5m"),
		RequestTimeout:        getEnvDuration("REQUEST_TIMEOUT", "30s"),
		SlackChannelID:        getEnv("SLACK_CHANNEL_ID", "C0392543PUY"),
		OllamaURL:             getEnv("OLLAMA_URL", ""),
		OllamaModel:           getEnv("OLLAMA_MODEL", "llama3.2"),
		RecapSchedule:         getEnv("RECAP_SCHEDULE", ""),
		RecapWeekday:          getEnvInt("RECAP_WEEKDAY", 1),
		RecapHour:             getEnvInt("RECAP_HOUR", 9),
		MusicProvider:         strings.ToLower(strings.TrimSpace(getEnv("MUSIC_PROVIDER", ProviderLastFM))),
		ListenBrainzToken:     os.Getenv("LISTENBRAINZ_TOKEN"),
		SpotifyClientID:       os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret:   os.Getenv("SPOTIFY_CLIENT_SECRET"),
		SpotifyRedirectURI:    getEnv("SPOTIFY_REDIRECT_URI", DefaultSpotifyRedirectURI),
	}

	if err := config.validateProvider(); err != nil {
		return nil, err
	}

	// Required environment variables
	requiredVars := map[string]*string{
		"SLACK_BOT_TOKEN": &config.SlackBotToken,
		"SLACK_APP_TOKEN": &config.SlackAppToken,
	}
	if config.MusicProvider == ProviderLastFM {
		requiredVars["LASTFM_API_KEY"] = &config.LastFMAPIKey
		requiredVars["LASTFM_API_SECRET"] = &config.LastFMAPISecret
	}

	// Check required variables
	for envVar, configField := range requiredVars {
		value := os.Getenv(envVar)
		if value == "" {
			return nil, fmt.Errorf("required environment variable %s is not set", envVar)
		}
		*configField = value
	}

	// Optional user list override
	if usersList := os.Getenv("USERS"); usersList != "" {
		config.Users = strings.Split(usersList, ",")
		// Trim whitespace from each user
		for i, user := range config.Users {
			config.Users[i] = strings.TrimSpace(user)
		}
	}

	return config, nil
}

// LoadForCLI loads configuration for CLI mode — only requires the music provider's credentials.
// Slack tokens are not required or validated.
func LoadForCLI() (*Config, error) {
	cfg := &Config{
		Users:                 DefaultUsers,
		LogLevel:              getEnv("LOG_LEVEL", "info"),
		LogFormat:             getEnv("LOG_FORMAT", "pretty"),
		Port:                  getEnvInt("PORT", 8080),
		ShutdownTimeout:       getEnvDuration("SHUTDOWN_TIMEOUT", "30s"),
		MaxConcurrentRequests: getEnvInt("MAX_CONCURRENT_REQUESTS", 10),
		CacheEnabled:          getEnvBool("CACHE_ENABLED", true),
		CacheTTL:              getEnvDuration("CACHE_TTL", "5m"),
		RequestTimeout:        getEnvDuration("REQUEST_TIMEOUT", "30s"),
		SlackChannelID:        "C0392543PUY",
		OllamaURL:             getEnv("OLLAMA_URL", ""),
		OllamaModel:           getEnv("OLLAMA_MODEL", "llama3.2"),
		RecapSchedule:         getEnv("RECAP_SCHEDULE", ""),
		RecapWeekday:          getEnvInt("RECAP_WEEKDAY", 1),
		RecapHour:             getEnvInt("RECAP_HOUR", 9),
		MusicProvider:         strings.ToLower(strings.TrimSpace(getEnv("MUSIC_PROVIDER", ProviderLastFM))),
		ListenBrainzToken:     os.Getenv("LISTENBRAINZ_TOKEN"),
		SpotifyClientID:       os.Getenv("SPOTIFY_CLIENT_ID"),
		SpotifyClientSecret:   os.Getenv("SPOTIFY_CLIENT_SECRET"),
		SpotifyRedirectURI:    getEnv("SPOTIFY_REDIRECT_URI", DefaultSpotifyRedirectURI),
	}

	if err := cfg.validateProvider(); err != nil {
		return nil, err
	}

	cfg.LastFMAPIKey = os.Getenv("LASTFM_API_KEY")
	cfg.LastFMAPISecret = os.Getenv("LASTFM_API_SECRET")

	if cfg.MusicProvider == ProviderLastFM && (cfg.LastFMAPIKey == "" || cfg.LastFMAPISecret == "") {
		return nil, fmt.Errorf("LASTFM_API_KEY and LASTFM_API_SECRET are required")
	}

	if users := os.Getenv("USERS"); users != "" {
		cfg.Users = strings.Split(users, ",")
		for i, user := range cfg.Users {
			cfg.Users[i] = strings.TrimSpace(user)
		}
	}

	return cfg, cfg.Validate()
}

// validateProvider checks MUSIC_PROVIDER, which decides which other settings are required.
func (c *Config) validateProvider() error {
	switch c.MusicProvider {
	case ProviderLastFM, ProviderListenBrainz:
		return nil
	default:
		return fmt.Errorf("invalid MUSIC_PROVIDER %q (valid: %s, %s)", c.MusicProvider, ProviderLastFM, ProviderListenBrainz)
	}
}

// Validate validates the configuration
func (c *Config) Validate() error {
	if len(c.Users) == 0 {
		return fmt.Errorf("at least one user must be configured")
	}

	if c.MaxConcurrentRequests <= 0 {
		return fmt.Errorf("max concurrent requests must be positive")
	}

	if c.CacheTTL <= 0 {
		return fmt.Errorf("cache TTL must be positive")
	}

	// Validate log level
	validLogLevels := []string{"debug", "info", "warn", "error"}
	validLevel := false
	for _, level := range validLogLevels {
		if strings.ToLower(c.LogLevel) == level {
			validLevel = true
			break
		}
	}
	if !validLevel {
		return fmt.Errorf("invalid log level: %s (valid: %v)", c.LogLevel, validLogLevels)
	}

	// Validate log format
	validLogFormats := []string{"pretty", "json"}
	validFormat := false
	for _, format := range validLogFormats {
		if strings.ToLower(c.LogFormat) == format {
			validFormat = true
			break
		}
	}
	if !validFormat {
		return fmt.Errorf("invalid log format: %s (valid: %v)", c.LogFormat, validLogFormats)
	}

	return nil
}

// GetLogLevel returns the slog.Level for the configured log level
func (c *Config) GetLogLevel() slog.Level {
	switch strings.ToLower(c.LogLevel) {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// GetLogFormat returns the log format as a string
func (c *Config) GetLogFormat() string {
	return strings.ToLower(c.LogFormat)
}

// Helper functions for environment variable parsing
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

func getEnvBool(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		if boolValue, err := strconv.ParseBool(value); err == nil {
			return boolValue
		}
	}
	return defaultValue
}

func getEnvDuration(key string, defaultValue string) time.Duration {
	value := getEnv(key, defaultValue)
	if duration, err := time.ParseDuration(value); err == nil {
		return duration
	}
	// If parsing fails, parse the default
	if duration, err := time.ParseDuration(defaultValue); err == nil {
		return duration
	}
	// Fallback to a reasonable default
	return 30 * time.Second
}
