package listenbrainz

import (
	"strings"
	"time"
)

// period says where the data for a user-facing period comes from.
//
// ListenBrainz statistics only cover calendar ranges and are recomputed about once a day, so the
// short periods are computed here from raw listens instead: that keeps "24h" and "7d" rolling
// and live, like Last.fm. Longer periods use the most recent *complete* calendar range, because
// the current one ("this_month") is nearly empty for the first days of every month.
type period struct {
	rolling    time.Duration // > 0: aggregate raw listens over this window
	statsRange string        // otherwise: the ListenBrainz stats range to request
}

func parsePeriod(p string) period {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "24h":
		return period{rolling: 24 * time.Hour}
	case "7d", "1w":
		return period{rolling: 7 * 24 * time.Hour}
	case "1m", "30d":
		return period{statsRange: "month"} // last complete calendar month
	case "3m", "90d":
		return period{statsRange: "quarter"}
	case "6m", "180d":
		return period{statsRange: "half_yearly"}
	case "1y", "12m", "365d":
		return period{statsRange: "year"}
	default:
		return period{statsRange: "all_time"}
	}
}

func is24HourPeriod(p string) bool {
	return strings.EqualFold(strings.TrimSpace(p), "24h")
}
