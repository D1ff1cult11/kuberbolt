package scoring

import (
	"testing"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/nostr"
)

func TestRankPrefersReputationAndFilters(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	providers := []nostr.DiscoveredProvider{
		{
			PubKey:    "new-spammer",
			CreatedAt: now.Unix(),
			Listing:   nostr.ServiceListing{PriceSats: 50},
		},
		{
			PubKey:    "trusted-pro",
			CreatedAt: now.Add(-2 * 24 * time.Hour).Unix(),
			Listing:   nostr.ServiceListing{PriceSats: 60},
			Reputations: []nostr.Reputation{
				{Rating: 5}, {Rating: 5}, {Rating: 4}, {Rating: 5}, {Rating: 5},
			},
		},
		{
			PubKey:    "blocked-node",
			CreatedAt: now.Unix(),
			Listing:   nostr.ServiceListing{PriceSats: 10},
			Reputations: []nostr.Reputation{
				{Rating: 5}, {Rating: 5}, {Rating: 5},
			},
		},
		{
			PubKey:    "over-budget",
			CreatedAt: now.Unix(),
			Listing:   nostr.ServiceListing{PriceSats: 500},
		},
	}

	ranked := Rank(providers, Options{
		MaxPriceSats: 100,
		Blocked:      map[string]bool{"blocked-node": true},
		Now:          now,
	})
	if len(ranked) != 2 {
		t.Fatalf("expected 2 ranked providers, got %d", len(ranked))
	}
	if ranked[0].Provider.PubKey != "trusted-pro" {
		t.Fatalf("expected trusted-pro first, got %s (score=%.4f vs %.4f)", ranked[0].Provider.PubKey, ranked[0].Score, ranked[1].Score)
	}
	if ranked[0].AvgRating != 4.8 || ranked[0].ReviewCount != 5 {
		t.Fatalf("unexpected stats: %+v", ranked[0])
	}
}
