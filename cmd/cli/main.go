package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/syakter/go-chuu/internal/cache"
	"github.com/syakter/go-chuu/internal/charts"
	"github.com/syakter/go-chuu/internal/commands"
	"github.com/syakter/go-chuu/internal/config"
	"github.com/syakter/go-chuu/internal/errors"
	"github.com/syakter/go-chuu/internal/lastfm"
	"github.com/syakter/go-chuu/internal/listenbrainz"
	"github.com/syakter/go-chuu/internal/logger"
	"github.com/syakter/go-chuu/internal/music"
	"github.com/syakter/go-chuu/internal/ollama"
	"github.com/syakter/go-chuu/internal/profile"
	"github.com/syakter/go-chuu/internal/types"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Load .env if present (same as bot; ignore missing file)
	godotenv.Load() //nolint:errcheck

	cfg, err := config.LoadForCLI()
	if err != nil {
		return fmt.Errorf("failed to load configuration: %w", err)
	}

	// Logger writes to stderr so it doesn't pollute stdout output
	log := logger.New(logger.Config{
		Format: logger.FormatPretty,
		Level:  slog.LevelError,
		Output: os.Stderr,
	})

	botCache := cache.NewInMemoryCache(1000)

	// Create the music provider and the chart generator that reads albums from it.
	tempDir := filepath.Join(os.TempDir(), "go-chuu-charts")
	var provider music.Provider
	var chartGen *charts.Generator
	switch cfg.MusicProvider {
	case config.ProviderListenBrainz:
		lbClient := listenbrainz.NewClient(cfg, botCache, log)
		provider = lbClient
		chartGen = charts.NewGeneratorFromSource(log, tempDir, lbClient)
	default:
		lastfmClient := lastfm.NewClient(cfg, botCache, log)
		provider = lastfmClient
		chartGen = charts.NewGenerator(log, tempDir, lastfmClient)
	}
	if err := chartGen.EnsureTempDir(); err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}

	// Create Ollama client (optional — only if OLLAMA_URL is set)
	var ollamaClient *ollama.Client
	if cfg.OllamaURL != "" {
		ollamaClient = ollama.NewClient(cfg.OllamaURL, cfg.OllamaModel, log)
		pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := ollamaClient.Ping(pingCtx); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: Ollama unreachable, AI features disabled: %v\n", err)
			ollamaClient = nil
		}
		pingCancel()
	}

	parser := commands.NewParser(cfg.Users)

	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Print(commands.GetHelpText())
		return nil
	}

	// Auto-prepend ! to known command names so users can write `go-chuu-cli top samin`
	knownCmds := map[string]bool{
		"help": true, "up": true, "uptime": true, "chart": true, "np": true,
		"track": true, "top": true, "ta": true, "topartist": true, "rp": true,
		"leaderboard": true, "artist": true, "kga": true, "kgt": true,
		"disco": true, "dt": true, "t": true, "rec": true, "hidden": true,
		"profile": true, "genres": true, "genre": true, "vibe": true, "airec": true, "recap": true,
		"affinity": true,
	}
	if knownCmds[strings.ToLower(args[0])] {
		args[0] = "!" + args[0]
	}

	message := strings.Join(args, " ")

	cmd, err := parser.Parse(message)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()

	return dispatch(ctx, cmd, provider, chartGen, ollamaClient)
}

func dispatch(ctx context.Context, cmd *types.Command, lf music.Provider, chartGen *charts.Generator, ollamaClient *ollama.Client) error {
	switch cmd.Type {
	case types.CommandHelp:
		fmt.Print(commands.GetHelpText())

	case types.CommandUptime:
		fmt.Printf("go-chuu CLI — started at %s\n", time.Now().Format(time.RFC3339))

	case types.CommandChart:
		return handleChart(ctx, cmd, chartGen)

	case types.CommandNowPlaying:
		return handleNowPlaying(ctx, lf)

	case types.CommandArtistFans:
		return handleArtistFans(ctx, cmd, lf)

	case types.CommandAlbumFans:
		return handleAlbumFans(ctx, cmd, lf)

	case types.CommandTrackFans:
		return handleTrackFans(ctx, cmd, lf)

	case types.CommandLeaderboard:
		return handleLeaderboard(ctx, lf)

	case types.CommandTopTracks:
		return handleTopTracks(ctx, cmd, lf)

	case types.CommandTopAlbums:
		return handleTopAlbums(ctx, cmd, lf)

	case types.CommandTopArtists:
		return handleTopArtists(ctx, cmd, lf)

	case types.CommandRecentTracks:
		return handleRecentTracks(ctx, cmd, lf)

	case types.CommandTopAlbumsAll:
		return handleTopAlbumsAll(ctx, cmd, lf)

	case types.CommandTopTracksAll:
		return handleTopTracksAll(ctx, cmd, lf)

	case types.CommandDisco:
		return handleDisco(ctx, cmd, lf)

	case types.CommandDiscoveryTrack:
		return handleDiscoveryTrack(ctx, cmd, lf)

	case types.CommandRecommend:
		return handleRecommend(ctx, cmd, lf)

	case types.CommandAIRec:
		return handleAIRec(ctx, cmd, lf, ollamaClient)

	case types.CommandHiddenGem:
		return handleHiddenGem(ctx, cmd, lf)

	case types.CommandAffinity:
		return handleAffinity(ctx, cmd, lf)

	case types.CommandProfile:
		return handleProfile(ctx, cmd, lf)

	case types.CommandTopGenres:
		return handleTopGenres(ctx, cmd, lf)

	case types.CommandVibe:
		return handleVibe(ctx, cmd, lf, ollamaClient)

	case types.CommandRecap:
		return handleRecap(cmd, lf, ollamaClient)

	default:
		fmt.Fprintf(os.Stderr, "Command not implemented\n")
		os.Exit(1)
	}

	return nil
}

// --- command handlers ---

func handleChart(ctx context.Context, cmd *types.Command, chartGen *charts.Generator) error {
	if chartGen == nil {
		return fmt.Errorf("!chart isn't available")
	}
	fileUpload, err := chartGen.GenerateAlbumChart(ctx, cmd.User, cmd.Period, cmd.ChartSize)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("Chart saved: %s\n", fileUpload.Path)

	// Try to open with OS viewer
	openCmd := "open"
	if runtime.GOOS == "linux" {
		openCmd = "xdg-open"
	} else if runtime.GOOS != "darwin" {
		// Unsupported OS — skip open attempt
		return nil
	}
	exec.Command(openCmd, fileUpload.Path).Start() //nolint:errcheck

	return nil
}

func handleNowPlaying(ctx context.Context, lf music.Provider) error {
	nowPlaying, err := lf.GetNowPlaying(ctx)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(nowPlaying) == 0 {
		fmt.Println("Nobody is listening to anything right now!")
		return nil
	}

	fmt.Println("What everyone is listening to right now:")
	fmt.Println()
	for user, track := range nowPlaying {
		fmt.Printf("%s is listening to %s\n", user, track)
	}

	return nil
}

func handleArtistFans(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	userCounts, err := lf.GetArtistScrobbles(ctx, cmd.Artist)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	printUserCounts(fmt.Sprintf("Top %s fans in Kagang:", cmd.Artist), userCounts)
	return nil
}

func handleAlbumFans(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	userCounts, err := lf.GetAlbumScrobbles(ctx, cmd.Artist, cmd.Album)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	printUserCounts(fmt.Sprintf("Top %s - %s fans in Kagang:", cmd.Artist, cmd.Album), userCounts)
	return nil
}

func handleTrackFans(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	userCounts, err := lf.GetTrackScrobbles(ctx, cmd.Artist, cmd.Track)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	printUserCounts(fmt.Sprintf("Top %s - %s fans in Kagang:", cmd.Artist, cmd.Track), userCounts)
	return nil
}

func handleLeaderboard(ctx context.Context, lf music.Provider) error {
	leaderboard, err := lf.GetWeeklyLeaderboard(ctx)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(leaderboard) > 0 {
		from := leaderboard[0].PeriodFrom.Format("2006/01/02")
		to := leaderboard[0].PeriodTo.Format("2006/01/02")
		fmt.Printf("Weekly Leaderboard (%s to %s):\n\n", from, to)
	} else {
		fmt.Println("Weekly Leaderboard:")
		fmt.Println()
	}

	for _, entry := range leaderboard {
		var prefix string
		switch entry.Rank {
		case 1:
			prefix = "1."
		case 2:
			prefix = "2."
		case 3:
			prefix = "3."
		default:
			prefix = fmt.Sprintf("%d.", entry.Rank)
		}
		fmt.Printf("%s %s: %d scrobbles\n", prefix, entry.Username, entry.Scrobbles)
	}

	return nil
}

func handleTopTracks(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	tracks, err := lf.GetUserTopTracks(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("%s's top tracks%s:\n\n", cmd.User, periodText(cmd.Period))
	for i, track := range tracks {
		fmt.Printf("%d. %s\n", i+1, track)
	}

	return nil
}

func handleTopAlbums(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	albums, err := lf.GetUserTopAlbums(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("%s's top albums%s:\n\n", cmd.User, periodText(cmd.Period))
	for i, album := range albums {
		fmt.Printf("%d. %s\n", i+1, album)
	}

	return nil
}

func handleTopArtists(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	artists, err := lf.GetUserTopArtists(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("%s's top artists%s:\n\n", cmd.User, periodText(cmd.Period))
	for i, artist := range artists {
		fmt.Printf("%d. %s\n", i+1, artist)
	}

	return nil
}

func handleRecentTracks(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	tracks, err := lf.GetUserRecentTracks(ctx, cmd.User, cmd.Limit)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("%s's recent tracks:\n\n", cmd.User)
	for i, track := range tracks {
		fmt.Printf("%d. %s\n", i+1, track)
	}

	return nil
}

func handleTopAlbumsAll(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	period := cmd.Period
	if period == "" {
		period = "7d"
	}

	albums, err := lf.GetTopAlbumsAcrossUsers(ctx, period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(albums) == 0 {
		fmt.Println("No albums found for the specified period!")
		return nil
	}

	fmt.Printf("Top albums in Kagang%s:\n\n", periodText(period))
	for i, album := range albums {
		fmt.Printf("%d. %s (%d scrobbles, %d users)\n", i+1, album.AlbumName, album.Playcount, album.UserCount)
	}

	return nil
}

func handleTopTracksAll(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	period := cmd.Period
	if period == "" {
		period = "7d"
	}

	tracks, err := lf.GetTopTracksAcrossUsers(ctx, period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(tracks) == 0 {
		fmt.Println("No tracks found for the specified period!")
		return nil
	}

	fmt.Printf("Top tracks in Kagang%s:\n\n", periodText(period))
	for i, track := range tracks {
		fmt.Printf("%d. %s (%d scrobbles, %d users)\n", i+1, track.TrackName, track.Playcount, track.UserCount)
	}

	return nil
}

func handleDisco(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	albums, err := lf.GetUserTopAlbumsByArtist(ctx, cmd.User, cmd.Artist, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(albums) == 0 {
		fmt.Printf("No albums by %s found for %s!\n", cmd.Artist, cmd.User)
		return nil
	}

	fmt.Printf("%s's top albums by %s:\n\n", cmd.User, cmd.Artist)
	for i, album := range albums {
		fmt.Printf("%d. %s\n", i+1, album)
	}

	return nil
}

func handleDiscoveryTrack(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	tracks, err := lf.GetUserTopTracksByArtist(ctx, cmd.User, cmd.Artist, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(tracks) == 0 {
		fmt.Printf("No tracks by %s found for %s!\n", cmd.Artist, cmd.User)
		return nil
	}

	fmt.Printf("%s's top tracks by %s:\n\n", cmd.User, cmd.Artist)
	for i, track := range tracks {
		fmt.Printf("%d. %s\n", i+1, track)
	}

	return nil
}

func handleRecommend(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	period := cmd.Period
	if period == "" {
		period = "overall"
	}

	recs, err := lf.GetGroupRecommendations(ctx, cmd.User, period)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(recs) == 0 {
		fmt.Printf("No recommendations found for %s — they might already listen to everything the group loves!\n", cmd.User)
		return nil
	}

	fmt.Printf("Artists the group loves that %s should check out%s:\n\n", cmd.User, periodText(period))
	for i, rec := range recs {
		if rec.UserPlaycount == 0 {
			fmt.Printf("%d. %s — %d group scrobbles (0 plays by %s)\n", i+1, rec.Name, rec.GroupTotal, cmd.User)
		} else {
			fmt.Printf("%d. %s — %d group scrobbles (%d plays by %s)\n", i+1, rec.Name, rec.GroupTotal, rec.UserPlaycount, cmd.User)
		}
	}

	return nil
}

func handleAIRec(ctx context.Context, cmd *types.Command, lf music.Provider, ol *ollama.Client) error {
	if ol == nil {
		return fmt.Errorf("AI features are not configured — set OLLAMA_URL to enable airec")
	}

	period := cmd.Period
	if period == "" {
		period = "overall"
	}

	artists, err := lf.GetUserTopArtists(ctx, cmd.User, period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	genres, _ := lf.GetUserTopGenres(ctx, cmd.User, period, 8)

	prompt := buildRecPrompt(cmd.User, artists, genres, periodText(period))
	response, err := ol.Chat(ctx, []ollama.Message{{Role: "user", Content: prompt}})
	if err != nil {
		return fmt.Errorf("AI model unavailable: %w", err)
	}

	fmt.Printf("AI recommendations for %s%s (via %s):\n\n%s\n", cmd.User, periodText(period), ol.Model(), response)
	return nil
}

func buildRecPrompt(username string, topArtists []string, topGenres []types.GenreCount, periodTxt string) string {
	var sb strings.Builder
	sb.WriteString("You are a music recommendation expert. Recommend 10 artists this listener would enjoy that are NOT already in their listening history.\n\n")
	sb.WriteString("Return a numbered list of exactly 10 artists, one per line, in this exact format:\n")
	sb.WriteString("1. Artist Name — one sentence (max 15 words) explaining the connection to their taste\n\n")
	sb.WriteString("Only return the numbered list. No preamble, no summary.\n\n")
	sb.WriteString(fmt.Sprintf("Listener: %s\n", username))
	if periodTxt != "" {
		sb.WriteString(fmt.Sprintf("Period: %s\n", strings.TrimPrefix(strings.TrimSpace(periodTxt), "for ")))
	}
	if len(topArtists) > 0 {
		sb.WriteString(fmt.Sprintf("Their top artists: %s\n", strings.Join(topArtists, ", ")))
	}
	if len(topGenres) > 0 {
		var genreNames []string
		for _, g := range topGenres {
			genreNames = append(genreNames, g.Name)
		}
		sb.WriteString(fmt.Sprintf("Their top genres: %s\n", strings.Join(genreNames, ", ")))
	}
	return sb.String()
}

func handleHiddenGem(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	period := cmd.Period
	if period == "" {
		period = "overall"
	}

	gems, err := lf.GetHiddenGem(ctx, cmd.User, period)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(gems) == 0 {
		fmt.Printf("No hidden gems found for %s!\n", cmd.User)
		return nil
	}

	fmt.Printf("%s's hidden gems%s:\n\n", cmd.User, periodText(period))
	for i, gem := range gems {
		var othersDesc string
		switch gem.OthersCount {
		case 0:
			othersDesc = "nobody else also listens"
		case 1:
			othersDesc = "1 other person also listens"
		default:
			othersDesc = fmt.Sprintf("%d others also listen", gem.OthersCount)
		}
		fmt.Printf("%d. %s — %d plays (%s)\n", i+1, gem.Name, gem.UserPlaycount, othersDesc)
	}

	return nil
}

// affinityDetailLimit is how many of the top matches get their shared artists spelled out
const affinityDetailLimit = 3

func handleAffinity(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	period := cmd.Period
	if period == "" {
		period = "overall"
	}

	scores, err := lf.GetAffinity(ctx, cmd.User, period)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(scores) == 0 {
		fmt.Printf("Not enough listening data to compare %s against the group%s.\n", cmd.User, periodText(period))
		return nil
	}

	fmt.Printf("Taste affinity for %s%s:\n\n", cmd.User, periodText(period))
	for i, score := range scores {
		var prefix string
		switch i {
		case 0:
			prefix = "👑."
		case 1:
			prefix = "🥈."
		case 2:
			prefix = "🥉."
		default:
			prefix = fmt.Sprintf("%d.", i+1)
		}

		fmt.Printf("%s %s — %.1f%% (%d shared artists)\n", prefix, score.Username, score.Score*100, score.SharedCount)

		if i < affinityDetailLimit && len(score.TopShared) > 0 {
			fmt.Printf("     %s\n", strings.Join(score.TopShared, ", "))
		}
	}

	return nil
}

func handleProfile(ctx context.Context, cmd *types.Command, provider music.Provider) error {
	lf, ok := provider.(*lastfm.Client)
	if !ok {
		return fmt.Errorf("!profile isn't available with ListenBrainz yet")
	}
	path, err := profile.Generate(ctx, lf.GetAPI(), cmd.User, cmd.Period)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	fmt.Printf("Profile saved: %s\n", path)

	openCmd := "open"
	if runtime.GOOS == "linux" {
		openCmd = "xdg-open"
	} else if runtime.GOOS != "darwin" {
		return nil
	}
	exec.Command(openCmd, path).Start() //nolint:errcheck

	return nil
}

func handleTopGenres(ctx context.Context, cmd *types.Command, lf music.Provider) error {
	genres, err := lf.GetUserTopGenres(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(genres) == 0 {
		fmt.Printf("No genre data found for %s.\n", cmd.User)
		return nil
	}

	fmt.Printf("%s's top genres%s:\n\n", cmd.User, periodText(cmd.Period))
	for i, genre := range genres {
		fmt.Printf("%d. %s\n", i+1, genre.Name)
	}

	return nil
}

func handleVibe(ctx context.Context, cmd *types.Command, lf music.Provider, ol *ollama.Client) error {
	if ol == nil {
		return fmt.Errorf("AI features are not configured — set OLLAMA_URL to enable vibe")
	}

	genres, err := lf.GetUserTopGenres(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	artists, err := lf.GetUserTopArtists(ctx, cmd.User, cmd.Period, 10)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(genres) == 0 && len(artists) == 0 {
		fmt.Printf("Not enough listening data found for %s.\n", cmd.User)
		return nil
	}

	var genreNames []string
	for _, g := range genres {
		genreNames = append(genreNames, g.Name)
	}

	var prompt strings.Builder
	prompt.WriteString("You are a witty music critic writing quick listener profiles for a group chat. ")
	prompt.WriteString("Write a 2-3 sentence description of this person's music taste based on their listening data. ")
	prompt.WriteString("Be specific — reference their actual artists and genres. Make it punchy and fun, like something you'd share with friends. ")
	prompt.WriteString("Don't be generic or wishy-washy.\n\n")
	prompt.WriteString(fmt.Sprintf("Listener: %s\n", cmd.User))
	if pt := periodText(cmd.Period); pt != "" {
		prompt.WriteString(fmt.Sprintf("Period: %s\n", strings.TrimPrefix(strings.TrimSpace(pt), "for ")))
	}
	if len(genreNames) > 0 {
		prompt.WriteString(fmt.Sprintf("Top genres: %s\n", strings.Join(genreNames, ", ")))
	}
	if len(artists) > 0 {
		prompt.WriteString(fmt.Sprintf("Top artists: %s\n", strings.Join(artists, ", ")))
	}

	response, err := ol.Chat(ctx, []ollama.Message{{Role: "user", Content: prompt.String()}})
	if err != nil {
		return fmt.Errorf("AI model unavailable: %w", err)
	}

	fmt.Printf("%s's vibe%s (via %s)\n\n%s\n", cmd.User, periodText(cmd.Period), ol.Model(), response)
	return nil
}

func handleRecap(cmd *types.Command, lf music.Provider, ol *ollama.Client) error {
	if ol == nil {
		return fmt.Errorf("AI features are not configured — set OLLAMA_URL to enable recap")
	}

	period := cmd.Period
	if period == "" {
		period = "7d"
	}

	// Use a generous timeout since we fetch all users concurrently
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	data, err := lf.FetchGroupRecapData(ctx, period)
	if err != nil {
		return fmt.Errorf("%s", errors.GetUserFriendlyMessage(err))
	}

	if len(data.Users) == 0 {
		fmt.Println("No listening activity found for this period.")
		return nil
	}

	prompt := buildRecapPromptCLI(data)
	response, err := ol.Chat(ctx, []ollama.Message{{Role: "user", Content: prompt}})
	if err != nil {
		return fmt.Errorf("AI model unavailable: %w", err)
	}

	fmt.Printf("Kagang listening recap%s (via %s)\n\n%s\n", periodText(period), ol.Model(), response)
	return nil
}

func buildRecapPromptCLI(data *types.GroupRecapData) string {
	var sb strings.Builder

	sb.WriteString("You are a witty music journalist writing a brief group listening recap for a friend group chat.\n")
	sb.WriteString("Write a 3-5 sentence narrative summary. Cover:\n")
	sb.WriteString("- What the group has been into overall (shared obsessions, standout albums or tracks)\n")
	sb.WriteString("- Notable individual trends (most active listener, anyone on a unique listening path)\n")
	sb.WriteString("- Any artists that appear across multiple people's lists (call out the shared obsession)\n")
	sb.WriteString("Be specific — reference real artists, albums, and names from the data. Keep it fun and conversational.\n")
	sb.WriteString("Write flowing prose, no bullet points.\n\n")

	sb.WriteString(fmt.Sprintf("Period: %s\n", data.Period))

	sb.WriteString("\nPer-listener data (username, total plays, top artists):\n")
	for _, u := range data.Users {
		if len(u.TopArtists) > 0 {
			sb.WriteString(fmt.Sprintf("- %s (%d plays): %s\n", u.Username, u.TotalPlays, strings.Join(u.TopArtists, ", ")))
		}
	}

	if len(data.TopAlbums) > 0 {
		limit := 5
		if len(data.TopAlbums) < limit {
			limit = len(data.TopAlbums)
		}
		sb.WriteString("\nTop albums across the group:\n")
		for _, a := range data.TopAlbums[:limit] {
			sb.WriteString(fmt.Sprintf("- %s (%d plays, %d listeners)\n", a.AlbumName, a.Playcount, a.UserCount))
		}
	}

	if len(data.TopTracks) > 0 {
		limit := 5
		if len(data.TopTracks) < limit {
			limit = len(data.TopTracks)
		}
		sb.WriteString("\nTop tracks across the group:\n")
		for _, t := range data.TopTracks[:limit] {
			sb.WriteString(fmt.Sprintf("- %s (%d plays)\n", t.TrackName, t.Playcount))
		}
	}

	return sb.String()
}

// --- helpers ---

func printUserCounts(title string, userCounts []types.UserCount) {
	fmt.Println(title)
	fmt.Println()
	for i, uc := range userCounts {
		var prefix string
		switch i {
		case 0:
			prefix = "1."
		case 1:
			prefix = "2."
		case 2:
			prefix = "3."
		default:
			prefix = fmt.Sprintf("%d.", i+1)
		}
		fmt.Printf("%s %s: %d scrobbles\n", prefix, uc.Username, uc.Playcount)
	}
}

func periodText(period string) string {
	if period == "" || period == "overall" {
		return " of all time"
	}
	switch period {
	case "7d", "1w":
		return " for the past 7 days"
	case "1m", "30d":
		return " for the past month"
	case "3m", "90d":
		return " for the past 3 months"
	case "6m", "180d":
		return " for the past 6 months"
	case "1y", "365d":
		return " for the past year"
	default:
		return fmt.Sprintf(" for period: %s", period)
	}
}
