package scoring

import (
	"math"
	"sort"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/nostr"
)

// ScoredProvider pairs a discovered Nostr provider with its local deterministic score.
type ScoredProvider struct {
	Provider    nostr.DiscoveredProvider `json:"provider"`
	Score       float64                  `json:"score"`
	AvgRating   float64                  `json:"avg_rating"`
	ReviewCount int                      `json:"review_count"`
}

// Options configures local provider filtering and ranking weights.
type Options struct {
	MaxPriceSats int64
	Blocked      map[string]bool
	Now          time.Time
}

// Rank filters out blocked or over-budget providers and sorts best-first.
// Weights: rating 0.50, review volume confidence 0.20, price efficiency 0.20, recency 0.10.
func Rank(providers []nostr.DiscoveredProvider, opts Options) []ScoredProvider {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	var refMax int64 = opts.MaxPriceSats
	if refMax <= 0 {
		for _, p := range providers {
			if p.Listing.PriceSats > refMax {
				refMax = p.Listing.PriceSats
			}
		}
	}

	out := make([]ScoredProvider, 0, len(providers))
	for _, p := range providers {
		if opts.Blocked != nil && opts.Blocked[p.PubKey] {
			continue
		}
		if opts.MaxPriceSats > 0 && p.Listing.PriceSats > opts.MaxPriceSats {
			continue
		}

		count := len(p.Reputations)
		normRating := 0.5 // neutral prior when unreviewed
		avgRating := 0.0
		if count > 0 {
			var sum float64
			for _, r := range p.Reputations {
				sum += float64(r.Rating)
			}
			avgRating = sum / float64(count)
			normRating = (avgRating - 1.0) / 4.0 // map 1..5 -> 0..1
		}

		confidence := math.Min(float64(count)/5.0, 1.0)

		priceEff := 0.5
		if refMax > 0 {
			priceEff = 1.0 - float64(p.Listing.PriceSats)/float64(refMax)
			if priceEff < 0 {
				priceEff = 0
			}
		}

		ageDays := now.Sub(time.Unix(p.CreatedAt, 0)).Hours() / 24.0
		if ageDays < 0 {
			ageDays = 0
		}
		freshness := math.Max(0, 1.0-ageDays/30.0)

		score := 0.50*normRating + 0.20*confidence + 0.20*priceEff + 0.10*freshness
		out = append(out, ScoredProvider{
			Provider:    p,
			Score:       math.Round(score*10000) / 10000,
			AvgRating:   math.Round(avgRating*100) / 100,
			ReviewCount: count,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Provider.Listing.PriceSats < out[j].Provider.Listing.PriceSats
	})
	return out
}
