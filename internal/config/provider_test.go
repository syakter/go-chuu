package config

import (
	"strings"
	"testing"
)

// providerEnv clears every variable the loaders read for provider selection and credentials.
func providerEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	for _, k := range []string{"MUSIC_PROVIDER", "LISTENBRAINZ_TOKEN", "LASTFM_API_KEY", "LASTFM_API_SECRET", "USERS"} {
		t.Setenv(k, "")
	}
	t.Setenv("SLACK_BOT_TOKEN", "xoxb-test")
	t.Setenv("SLACK_APP_TOKEN", "xapp-test")
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

func TestLoaders_ProviderSelection(t *testing.T) {
	loaders := map[string]func() (*Config, error){
		"Load":         Load,
		"LoadEmbedded": LoadEmbedded,
		"LoadForCLI":   LoadForCLI,
	}

	for name, load := range loaders {
		t.Run(name+"/default is lastfm and needs its keys", func(t *testing.T) {
			providerEnv(t, nil)
			if _, err := load(); err == nil || !strings.Contains(err.Error(), "LASTFM_API_") {
				t.Fatalf("want a missing Last.fm credential error, got %v", err)
			}

			providerEnv(t, map[string]string{"LASTFM_API_KEY": "k", "LASTFM_API_SECRET": "s"})
			cfg, err := load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MusicProvider != ProviderLastFM {
				t.Errorf("MusicProvider = %q, want %q", cfg.MusicProvider, ProviderLastFM)
			}
		})

		t.Run(name+"/listenbrainz needs no Last.fm keys", func(t *testing.T) {
			providerEnv(t, map[string]string{"MUSIC_PROVIDER": " ListenBrainz ", "LISTENBRAINZ_TOKEN": "tok"})
			cfg, err := load()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MusicProvider != ProviderListenBrainz || cfg.ListenBrainzToken != "tok" {
				t.Errorf("got provider %q token %q", cfg.MusicProvider, cfg.ListenBrainzToken)
			}
		})

		t.Run(name+"/unknown provider is rejected", func(t *testing.T) {
			providerEnv(t, map[string]string{"MUSIC_PROVIDER": "librefm", "LASTFM_API_KEY": "k", "LASTFM_API_SECRET": "s"})
			if _, err := load(); err == nil || !strings.Contains(err.Error(), "MUSIC_PROVIDER") {
				t.Fatalf("want an invalid MUSIC_PROVIDER error, got %v", err)
			}
		})
	}
}
