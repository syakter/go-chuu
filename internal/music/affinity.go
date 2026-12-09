package music

import (
	"math"
	"sort"
	"strings"

	"github.com/syakter/go-chuu/internal/types"
)

// AffinityArtistLimit is how many top artists per user feed the similarity calculation.
// Higher than the 100 used by !rec/!hidden because overlap coverage is the whole signal here.
const AffinityArtistLimit = 200

// AffinityTopSharedCount is how many driving artists are reported per match
const AffinityTopSharedCount = 3

// AffinityMinArtists is the smallest vector worth scoring. Below this, cosine similarity measures
// coincidence rather than taste — two users with three artists each sharing two would score 90%+.
const AffinityMinArtists = 5

// contribution is one shared artist's share of the dot product between two users
type contribution struct {
	artist string
	weight float64
}

// ComputeAffinity scores every user in vectors against target using cosine similarity over
// log-scaled playcounts. Log scaling damps raw listening volume so the score reflects agreement
// on proportions rather than on who scrobbles more. Vectors are compared over the union of both
// artist sets with missing artists treated as zero — comparing only the intersection would be
// degenerate, since two users sharing a single artist would score a perfect 1.0.
//
// Scores are best read as a ranking, not as an intuitive percentage. Over 200-artist vectors most
// of each vector is non-overlapping tail, so real scores cluster well below 1.0 and nobody sees
// 95%. For the same reason scores are not comparable across periods — a short period yields small
// vectors and systematically higher numbers.
//
// It is deliberately pure (no network, no client state) so the scoring can be tested directly.
func ComputeAffinity(target string, vectors map[string]map[string]int, canonical, display map[string]string) []types.AffinityScore {
	targetLower := strings.ToLower(target)

	targetVec, ok := vectors[targetLower]
	if !ok || len(targetVec) == 0 {
		return nil
	}

	// Pre-compute the target's log-scaled vector and its norm once
	targetLog := make(map[string]float64, len(targetVec))
	var targetNorm float64
	for _, artist := range sortedKeys(targetVec) {
		w := logWeight(targetVec[artist])
		if w == 0 {
			continue
		}
		targetLog[artist] = w
		targetNorm += w * w
	}
	targetNorm = math.Sqrt(targetNorm)
	if targetNorm == 0 || len(targetLog) < AffinityMinArtists {
		return nil
	}

	scores := make([]types.AffinityScore, 0, len(vectors))

	for userLower, vec := range vectors {
		if userLower == targetLower {
			continue
		}

		var dot, otherNorm float64
		shared, counted := 0, 0
		contributions := make([]contribution, 0, len(targetLog))

		for _, artist := range sortedKeys(vec) {
			w := logWeight(vec[artist])
			if w == 0 {
				continue
			}
			otherNorm += w * w
			counted++

			if tw, inTarget := targetLog[artist]; inTarget {
				product := tw * w
				dot += product
				shared++
				contributions = append(contributions, contribution{artist: artist, weight: product})
			}
		}

		otherNorm = math.Sqrt(otherNorm)
		if otherNorm == 0 || counted < AffinityMinArtists {
			continue
		}

		// Rank the artists driving the match by their contribution to the dot product,
		// with the artist name as a tiebreak so the output is stable across runs.
		sort.Slice(contributions, func(i, j int) bool {
			if contributions[i].weight != contributions[j].weight {
				return contributions[i].weight > contributions[j].weight
			}
			return contributions[i].artist < contributions[j].artist
		})

		topShared := make([]string, 0, AffinityTopSharedCount)
		for i, contrib := range contributions {
			if i >= AffinityTopSharedCount {
				break
			}
			name := canonical[contrib.artist]
			if name == "" {
				name = contrib.artist
			}
			topShared = append(topShared, name)
		}

		name := display[userLower]
		if name == "" {
			name = userLower
		}

		scores = append(scores, types.AffinityScore{
			Username:    name,
			Score:       dot / (targetNorm * otherNorm),
			SharedCount: shared,
			TopShared:   topShared,
		})
	}

	// Map iteration is randomised and these results are cached, so the tiebreak matters
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].Score != scores[j].Score {
			return scores[i].Score > scores[j].Score
		}
		return strings.ToLower(scores[i].Username) < strings.ToLower(scores[j].Username)
	})

	return scores
}

// sortedKeys returns a map's keys in a stable order. Floating-point addition is not associative,
// so accumulating a dot product or norm in Go's randomised map order makes the result vary in its
// last bits between runs — enough to break the score-then-name sort and reorder tied users.
func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// logWeight converts a raw playcount into a log-scaled vector component
func logWeight(playcount int) float64 {
	if playcount <= 0 {
		return 0
	}
	return math.Log(1 + float64(playcount))
}
