# go-chuu 🎵

A sophisticated Slack bot that provides music statistics and social features for Last.fm users. Originally designed for the "Kagang" music community, go-chuu helps groups discover music trends, compare listening habits, and stay connected through shared musical experiences.

## Features ✨

### 🎯 Core Commands
- **Now Playing** (`!np`): See what everyone in your group is currently listening to
- **Artist Fans** (`artistname` or `!artist artistname`): Find the biggest fans of any artist in your group
- **Album/Track Fans** (`album by artist`, `!t track by artist`): Compare listening counts for specific releases
- **Personal Stats** (`!top`, `!track`, `!ta`, `!rp`): Individual top albums, tracks, artists, and recent plays
- **Group Stats** (`!kga`, `!kgt`): Most popular content across your entire group
- **Leaderboards** (`!leaderboard`): Weekly scrobble competitions
- **Visual Charts** (`!chart`): Generate album artwork grids (2×2 up to 10×10)
- **Music Discovery** (`!disco`, `!dt`, `!rec`, `!hidden`, `!affinity`): Explore new music based on group listening habits
- **Profile Cards** (`!profile`): Formatted profile card with top artists, albums, tracks, and recent plays

### 🤖 AI Features (requires Ollama)
- **Taste Profile** (`!vibe`): AI-written description of a user's music taste based on their top artists and genres
- **AI Recommendations** (`!airec`): Artist recommendations tailored to a user's listening history, outside what they already know
- **Top Genres** (`!genres`): A user's most-listened genres derived from their top artists
- **Group Recap** (`!recap`): AI narrative summary of what the group has been listening to — shared obsessions, standout albums, and individual trends. Can also be posted automatically on a schedule.

### 🚀 Technical Features
- **High Performance**: Parallel API processing with configurable concurrency limits
- **Smart Caching**: In-memory cache with TTL to reduce API calls and improve response times
- **Robust Error Handling**: Graceful degradation and user-friendly error messages
- **Input Validation**: Comprehensive validation and sanitization of user commands
- **Observability**: Structured logging with multiple levels and performance metrics
- **Security**: Environment-based configuration with no hardcoded secrets

## Quick Start 🚀

### Prerequisites
- Go 1.27+
- Slack Bot Token and App Token
- Last.fm API credentials

### Installation

1. **Clone the repository**
   ```bash
   git clone https://github.com/syakter/go-chuu.git
   cd go-chuu
   ```

2. **Install dependencies**
   ```bash
   go mod download
   ```

3. **Configure environment variables**
   ```bash
   cp .env.example .env
   # Edit .env with your credentials
   ```

4. **Build and run**
   ```bash
   go build -o go-chuu ./cmd/bot
   ./go-chuu
   ```

### Docker Deployment

```bash
# Build image
docker build -t go-chuu .

# Run with environment file
docker run --env-file .env --network=host go-chuu
```

## Configuration 📋

### Required Environment Variables

| Variable | Description | Example |
|----------|-------------|---------|
| `SLACK_BOT_TOKEN` | Slack Bot User OAuth Token | `xoxb-...` |
| `SLACK_APP_TOKEN` | Slack App Token | `xapp-...` |
| `LASTFM_API_KEY` | Last.fm API Key (only when `MUSIC_PROVIDER=lastfm`) | `abc123...` |
| `LASTFM_API_SECRET` | Last.fm API Secret (only when `MUSIC_PROVIDER=lastfm`) | `def456...` |

### Optional Configuration

| Variable | Default | Description |
|----------|---------|-------------|
| `LOG_LEVEL` | `info` | Logging level (debug, info, warn, error) |
| `MUSIC_PROVIDER` | `lastfm` | Where listening data comes from: `lastfm` or `listenbrainz` |
| `LISTENBRAINZ_TOKEN` | _(none)_ | Optional ListenBrainz user token; reads work without one |
| `USERS` | [default list] | Comma-separated usernames on the selected provider |
| `MAX_CONCURRENT_REQUESTS` | `10` | Maximum parallel API requests |
| `CACHE_ENABLED` | `true` | Enable/disable response caching |
| `CACHE_TTL` | `5m` | Cache time-to-live |
| `REQUEST_TIMEOUT` | `30s` | API request timeout |
| `SHUTDOWN_TIMEOUT` | `30s` | Graceful shutdown timeout |
| `SLACK_CHANNEL_ID` | `C0392543PUY` | Default Slack channel for uploads |

### Using ListenBrainz instead of Last.fm

Set `MUSIC_PROVIDER=listenbrainz` to read listening data from [ListenBrainz](https://listenbrainz.org)
(genres come from MusicBrainz through ListenBrainz). No API key is needed. Set `USERS` to everyone's
**ListenBrainz** usernames: the default list is Last.fm usernames.

Differences from Last.fm:

- `!profile` isn't available yet; it still uses Last.fm-only APIs.
- `!chart` covers come from the [Cover Art Archive](https://coverartarchive.org). Albums ListenBrainz
  hasn't matched to MusicBrainz yet (often listens from the last few hours) show as a grey tile with
  their name.
- `24h` and `7d` are rolling windows computed from each user's listens, so they're live.
- The bot reads every user's full listen history in the background and keeps it up to date, saved in
  `listenbrainz-index.json.gz` next to the binary. All-time lookups (artist/album/track searches,
  recommendations) use it, so counts are exact and include artists outside a user's top 1,000. The
  first read takes about 4 seconds per 1,000 listens per user; until a user's history is finished,
  lookups use ListenBrainz's statistics or, without those, the listens read so far (at least the
  latest 5,000).
- Artist counts include only the main artist, as on Last.fm: a feature ("Big Bank (feat. T.I.)")
  counts for Big K.R.I.T., not T.I. Album and track searches still find songs an artist is
  co-credited on.
- Longer periods use ListenBrainz's statistics for the last *complete* calendar range (`1m` = last
  month, `3m` = last quarter, `6m` = last half-year, `1y` = last year). ListenBrainz recomputes these
  about once a day, so they can lag by up to a day.
- Fan lookups (`!artist`, `!t`, album fans), `!disco` and `!dt` search each user's all-time top
  1,000 artists, albums or tracks. Anything outside someone's top 1,000 counts as 0.

### Live now playing from Spotify (optional)

ListenBrainz only knows what someone is playing once its Spotify import catches up, which can take
hours. With a Spotify app configured, `!np` asks Spotify directly for everyone who has linked their
account, and falls back to ListenBrainz for everyone else.

1. Create an app at https://developer.spotify.com/dashboard (the owner needs Spotify Premium). Add
   the redirect URI `http://127.0.0.1:8888/callback` and select the Web API.
2. Under **User Management**, add each person who will link, with the email address on their Spotify
   account. Personal apps allow the owner plus up to 5 other users.
3. Add the app's credentials to the server's `.env` and restart the bot:
   ```
   SPOTIFY_CLIENT_ID=...
   SPOTIFY_CLIENT_SECRET=...
   # SPOTIFY_REDIRECT_URI=http://127.0.0.1:8888/callback  (must match the dashboard)
   ```
4. Each person runs `!spotify link <user>`, opens the sign-in link and approves. Their browser then
   goes to a `http://127.0.0.1:8888/callback?code=...` page that won't load; they copy that address
   and send `!spotify <address>` within 15 minutes. The code in it works once and only together with
   the app's secret.

Refresh tokens are kept in `spotify-tokens.json` next to the binary (mode 0600). `!spotify` lists
who's linked; `!spotify unlink <user>` removes one.

### AI Configuration (Ollama)

AI features are optional and require a running [Ollama](https://ollama.com) instance accessible from the bot's server.

| Variable | Default | Description |
|----------|---------|-------------|
| `OLLAMA_URL` | *(disabled)* | Ollama server URL, e.g. `http://192.168.1.x:11434`. Leave unset to disable AI features. |
| `OLLAMA_MODEL` | `llama3.2` | Model to use for inference, e.g. `llama3.1:8b` |
| `RECAP_SCHEDULE` | *(disabled)* | Automatic recap schedule: `weekly` or `monthly` |
| `RECAP_WEEKDAY` | `1` | Day of week for weekly recap (0=Sunday … 6=Saturday) |
| `RECAP_HOUR` | `9` | Hour of day to post the scheduled recap (0–23) |

**Setting up Ollama on a separate machine (e.g. a home PC with a GPU):**

1. Install Ollama and pull a model: `ollama pull llama3.1:8b`
2. Set `OLLAMA_HOST=0.0.0.0:11434` so Ollama accepts LAN connections
3. Allow port 11434 through your firewall
4. Set `OLLAMA_URL=http://<machine-ip>:11434` in the bot's `.env`

At startup the bot logs whether Ollama is reachable and which model is loaded.

## Commands Reference 📖

### Basic Usage
| Command | Description |
|---------|-------------|
| `!help` | Show all available commands |
| `!up` / `!uptime` | Display bot uptime |

### Group Listening
| Command | Description |
|---------|-------------|
| `!np` | Show what everyone is currently playing |
| `!spotify link <user>` | Link a Spotify account so `!np` is live for that user (needs the Spotify setup above) |
| `!leaderboard` | Weekly scrobble leaderboard |
| `!kga [period]` | Group's top albums in a period |
| `!kgt [period]` | Group's top tracks in a period |

### Fan Lookup
| Command | Description |
|---------|-------------|
| `Radiohead` | Show top Radiohead fans in the group |
| `!artist Radiohead` | Same as above (explicit form) |
| `OK Computer by Radiohead` | Show top fans of a specific album |
| `!t Creep by Radiohead` | Show top fans of a specific track |

### Personal Stats
| Command | Description |
|---------|-------------|
| `!top username [period]` | Top albums for a user |
| `!track username [period]` | Top tracks for a user |
| `!ta username [period]` | Top artists for a user |
| `!rp username [limit]` | Recent tracks (default 5, max 20) |
| `!profile username [period]` | Profile card — top artists, albums, tracks, and recent plays |

### Visual Charts
| Command | Description |
|---------|-------------|
| `!chart username [period] [size]` | Album artwork grid. Size is `NxN` or `N` (2–10, default 3) |

### Music Discovery
| Command | Description |
|---------|-------------|
| `!disco username artist` | User's top albums by a specific artist |
| `!dt username artist` | User's top tracks by a specific artist |
| `!rec username [period]` | Artists the group loves that the user hasn't explored |
| `!hidden username [period]` | User's hidden gems — artists they love that nobody else listens to |
| `!affinity username [period]` | Ranks group members by how similar their taste is to the user, with the shared artists driving each match |

### AI Commands
Requires `OLLAMA_URL` to be configured.

| Command | Description |
|---------|-------------|
| `!genres username [period]` | Top music genres for a user, derived from their top artists |
| `!vibe username [period]` | AI-written taste profile — a punchy 2–3 sentence description of the user's listening |
| `!airec username [period]` | 10 AI-recommended artists outside the user's current listening history |
| `!recap [period]` | AI narrative summary of recent group listening: shared obsessions, most active listener, standout releases (default: 7d) |

### Time Periods
| Value | Meaning |
|-------|---------|
| `24h` | Past 24 hours (chart only) |
| `7d` | Past 7 days |
| `1m` | Past month |
| `3m` | Past 3 months |
| `6m` | Past 6 months |
| `1y` | Past year |
| `overall` | All time (default) |

## Architecture 🏗️

```
cmd/
├── bot/           # Slack bot entry point
└── cli/           # CLI for local testing
internal/
├── cache/         # Caching layer with TTL support
├── charts/        # Album chart image generation
├── commands/      # Command parsing and validation
├── config/        # Configuration management
├── errors/        # Custom error types
├── lastfm/        # Last.fm API client with concurrency
├── listenbrainz/  # ListenBrainz client (alternative music provider)
├── music/         # Provider interface shared by Last.fm and ListenBrainz
├── ollama/        # Ollama HTTP client for local LLM inference
├── profile/       # Profile card data fetching and formatting
├── slack/         # Slack event handling
└── types/         # Shared type definitions
```

### Key Design Principles
- **Clean Architecture**: Separated concerns with dependency injection
- **Concurrent Processing**: Parallel API calls for improved performance
- **Graceful Error Handling**: Fails gracefully with meaningful user feedback
- **Comprehensive Testing**: Unit tests for all core components
- **Observability**: Structured logging and performance metrics

## Development 🛠️

### Running Tests
```bash
# Run all tests
go test ./...

# Run with coverage
go test -cover ./...

# Run specific package tests
go test ./internal/commands
```

### Code Quality
```bash
# Format code
go fmt ./...

# Lint code (requires golangci-lint)
golangci-lint run

# Vet code
go vet ./...
```

### Building
```bash
# Build for current platform (with build info)
make build

# Build with embedded API keys (requires .env file)
make build-with-keys

# Cross-compile for Windows (perfect for ARM Mac → Windows workflow)
make build-windows-with-keys

# Create release builds for all platforms
make release-with-keys

# See all available targets
make help
```

**Legacy commands (still work):**
```bash
# Build for current platform
go build -o go-chuu ./cmd/bot

# Cross-compile for Linux
GOOS=linux GOARCH=amd64 go build -o go-chuu-linux ./cmd/bot
```

## Deployment 🚀

### Docker
```dockerfile
# Multi-stage build for smaller image
FROM golang:1.27-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -o go-chuu ./cmd/bot

FROM alpine:latest
RUN apk --no-cache add ca-certificates
WORKDIR /root/
COPY --from=builder /app/go-chuu .
CMD ["./go-chuu"]
```

### Kubernetes
```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: go-chuu
spec:
  replicas: 1
  selector:
    matchLabels:
      app: go-chuu
  template:
    metadata:
      labels:
        app: go-chuu
    spec:
      containers:
      - name: go-chuu
        image: go-chuu:latest
        envFrom:
        - secretRef:
            name: go-chuu-secrets
```

## Contributing 🤝

1. **Fork the repository**
2. **Create a feature branch** (`git checkout -b feature/amazing-feature`)
3. **Make your changes** with tests
4. **Run the test suite** (`go test ./...`)
5. **Commit your changes** (`git commit -m 'Add amazing feature'`)
6. **Push to the branch** (`git push origin feature/amazing-feature`)
7. **Open a Pull Request**

### Code Style Guidelines
- Follow standard Go formatting (`go fmt`)
- Write comprehensive tests for new features
- Use meaningful commit messages
- Document public APIs
- Handle errors gracefully

## Troubleshooting 🔧

### Common Issues

**Bot not responding to mentions**
- Verify `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` are correct
- Check bot has necessary OAuth scopes (`app_mentions:read`, `chat:write`)
- Ensure bot is invited to the channel

**Last.fm API errors**
- Verify API credentials are valid
- Check rate limiting (bot automatically handles this)
- Ensure usernames exist on Last.fm

**Performance issues**
- Increase `MAX_CONCURRENT_REQUESTS` for faster responses
- Enable caching with appropriate `CACHE_TTL`
- Monitor logs for API timeout errors

### Monitoring
```bash
# View logs with structured output
docker logs go-chuu | grep "level=error"

# Monitor cache performance
curl http://localhost:8080/metrics  # If metrics endpoint added
```

## Changelog 📝

### v2.0.0 - Major Refactor
- ✨ Complete architecture redesign with clean separation of concerns
- 🚀 Added parallel processing for significant performance improvements
- 💾 Implemented intelligent caching system
- 🛡️ Enhanced security with environment-based configuration
- 🧪 Comprehensive test suite with >90% coverage
- 📊 Structured logging and error handling
- 🐳 Docker support and deployment configurations
- 📖 Complete documentation and setup guides

### v1.0.0 - Initial Release
- Basic Slack bot functionality
- Last.fm API integration
- Core music statistics commands

## License 📄

This project is licensed under the MIT License - see the [LICENSE](LICENSE) file for details.

## Acknowledgments 🙏

- [Last.fm API](https://www.last.fm/api) for music data
- [Slack API](https://api.slack.com/) for bot platform
- [topster.gg](http://topster.gg/) for album chart data
- The Kagang community for inspiration and testing

---

**Made with ❤️ for music lovers everywhere**
