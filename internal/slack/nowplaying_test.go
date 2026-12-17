package slack

import (
	"strings"
	"testing"
	"time"

	"github.com/syakter/go-chuu/internal/types"
)

func TestFormatNowPlaying(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 33, 0, 0, time.UTC)
	last := []types.LastPlayed{
		{Username: "odesmut", Track: "Shibu - TAUBA", At: now.Add(-35 * time.Minute)},
		{Username: "Homiealmaya", Track: "Random Axe - Random Call", At: now.Add(-106 * time.Minute)},
		{Username: "flyestshit", Track: "El Gran Combo - Brujeria", At: now.Add(-30 * time.Hour)},
		{Username: "colbster411", Track: "Thr33 - Neva Have I", At: now.Add(-80 * time.Hour)},
	}
	lastText := "\n*Last played:*\n" +
		"• odesmut: Shibu - TAUBA (35 min ago)\n" +
		"• Homiealmaya: Random Axe - Random Call (1h 46m ago)\n" +
		"• flyestshit: El Gran Combo - Brujeria (1 day ago)\n" +
		"• colbster411: Thr33 - Neva Have I (3 days ago)\n"

	// Users playing now are left out of last played, matching case-insensitively.
	got := formatNowPlaying(map[string]string{"Odesmut": "Mach-Hommy - Folk", "colbster411": "Thr33 - Again"}, last, now)
	want := "*Listening now:*\n• colbster411: Thr33 - Again\n• Odesmut: Mach-Hommy - Folk\n" +
		"\n*Last played:*\n" +
		"• Homiealmaya: Random Axe - Random Call (1h 46m ago)\n" +
		"• flyestshit: El Gran Combo - Brujeria (1 day ago)\n"
	if got != want {
		t.Errorf("live and last:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// Everyone playing: no last played section.
	everyone := map[string]string{"odesmut": "a", "Homiealmaya": "b", "flyestshit": "c", "colbster411": "d"}
	if got := formatNowPlaying(everyone, last, now); strings.Contains(got, "Last played") {
		t.Errorf("everyone playing but got a last played section:\n%s", got)
	}

	if got, want := formatNowPlaying(nil, last, now), "Nobody is listening right now.\n"+lastText; got != want {
		t.Errorf("nobody live:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if got := formatNowPlaying(nil, nil, now); got != "Nobody is listening to anything right now! 🎵" {
		t.Errorf("nothing at all: got %q", got)
	}
	if s := timeAgo(20 * time.Second); s != "just now" {
		t.Errorf("timeAgo(20s) = %q", s)
	}
}

func TestMergeNowPlaying_SpotifyWins(t *testing.T) {
	got := mergeNowPlaying(
		map[string]string{"odesmut": "Old - Song", "Homiealmaya": "A - B"},
		map[string]string{"Odesmut": "Shibu - TAUBA"},
	)
	if len(got) != 2 || got["Odesmut"] != "Shibu - TAUBA" || got["Homiealmaya"] != "A - B" {
		t.Errorf("got %v", got)
	}
}
