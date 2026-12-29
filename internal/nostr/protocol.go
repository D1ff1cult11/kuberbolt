package nostr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/identity"
)

type Profile struct {
	Name  string `json:"name"`
	About string `json:"about,omitempty"`
	Lud16 string `json:"lud16,omitempty"`
}

type ServiceListing struct {
	ServiceName        string `json:"service_name"`
	ServiceDescription string `json:"service_description,omitempty"`
	Category           string `json:"category"`
	PriceSats          int64  `json:"price_sats"`
	PriceUnit          string `json:"price_unit"`
}

type Reputation struct {
	AuthorPubKey string `json:"author_pubkey"`
	TargetPubKey string `json:"target_pubkey"`
	JobID        string `json:"job_id"`
	Rating       int    `json:"rating"`
	Comment      string `json:"comment,omitempty"`
	CreatedAt    int64  `json:"created_at"`
}

type DiscoveredProvider struct {
	PubKey      string         `json:"pubkey"`
	Profile     Profile        `json:"profile"`
	Listing     ServiceListing `json:"listing"`
	ListingID   string         `json:"listing_event_id"`
	CreatedAt   int64          `json:"created_at"`
	Reputations []Reputation   `json:"reputations"`
}

type HandshakePayload struct {
	Action string `json:"action"` // "resolve_endpoint" or "endpoint_reply"
	JobID  string `json:"job_id"`
	Host   string `json:"host,omitempty"`
	Port   int    `json:"port,omitempty"`
}

func categoryHashtag(category string) string {
	c := NormalizeTag(category)
	if !strings.HasPrefix(c, "kuberbolt/") {
		return "kuberbolt/" + c
	}
	return c
}

func PublishProfile(ctx context.Context, c *Client, id *identity.Identity, p Profile) (*Event, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	ev := &Event{Kind: KindProfile, Content: string(b)}
	if err := ev.Sign(id); err != nil {
		return nil, err
	}
	if _, err := c.Publish(ctx, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

func PublishListing(ctx context.Context, c *Client, id *identity.Identity, s ServiceListing) (*Event, error) {
	if s.PriceSats <= 0 {
		return nil, errors.New("price_sats must be positive")
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	ev := &Event{
		Kind: KindServiceListing,
		Tags: [][]string{
			{"d", id.PubKeyHex()},
			{"t", categoryHashtag(s.Category)},
		},
		Content: string(b),
	}
	if err := ev.Sign(id); err != nil {
		return nil, err
	}
	if _, err := c.Publish(ctx, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// DiscoverProviders fetches kind:31990 listings for category, deduplicates newest per author,
// then performs ONE batched query each for kind:0 profiles and kind:30382 NIP-85 reputations.
func DiscoverProviders(ctx context.Context, c *Client, category string, maxPriceSats int64, limit int) ([]DiscoveredProvider, error) {
	if limit <= 0 {
		limit = 50
	}
	listings, err := c.Query(ctx, Filter{
		Kinds: []int{KindServiceListing},
		TagT:  []string{categoryHashtag(category)},
		Limit: limit,
	})
	if err != nil {
		return nil, err
	}

	latest := make(map[string]*Event)
	for _, ev := range listings {
		if prev, ok := latest[ev.PubKey]; !ok || ev.CreatedAt > prev.CreatedAt {
			latest[ev.PubKey] = ev
		}
	}

	authors := make([]string, 0, len(latest))
	parsed := make(map[string]ServiceListing, len(latest))
	for pk, ev := range latest {
		var s ServiceListing
		if err := json.Unmarshal([]byte(ev.Content), &s); err != nil {
			continue
		}
		if maxPriceSats > 0 && s.PriceSats > maxPriceSats {
			continue
		}
		parsed[pk] = s
		authors = append(authors, pk)
	}
	if len(authors) == 0 {
		return nil, nil
	}

	profiles := make(map[string]Profile, len(authors))
	if profEvs, err := c.Query(ctx, Filter{Kinds: []int{KindProfile}, Authors: authors}); err == nil {
		profLatest := make(map[string]*Event)
		for _, ev := range profEvs {
			if prev, ok := profLatest[ev.PubKey]; !ok || ev.CreatedAt > prev.CreatedAt {
				profLatest[ev.PubKey] = ev
			}
		}
		for pk, ev := range profLatest {
			var p Profile
			if json.Unmarshal([]byte(ev.Content), &p) == nil {
				profiles[pk] = p
			}
		}
	}

	reps := make(map[string][]Reputation, len(authors))
	if repEvs, err := c.Query(ctx, Filter{Kinds: []int{KindReputation}, TagP: authors}); err == nil {
		for _, ev := range repEvs {
			target := ev.TagValue("p")
			if target == "" {
				continue
			}
			rating, err := strconv.Atoi(ev.TagValue("rating"))
			if err != nil || rating < 1 || rating > 5 {
				continue
			}
			reps[target] = append(reps[target], Reputation{
				AuthorPubKey: ev.PubKey,
				TargetPubKey: target,
				JobID:        ev.TagValue("job_id"),
				Rating:       rating,
				Comment:      ev.Content,
				CreatedAt:    ev.CreatedAt,
			})
		}
	}

	out := make([]DiscoveredProvider, 0, len(authors))
	for _, pk := range authors {
		ev := latest[pk]
		out = append(out, DiscoveredProvider{
			PubKey:      pk,
			Profile:     profiles[pk],
			Listing:     parsed[pk],
			ListingID:   ev.ID,
			CreatedAt:   ev.CreatedAt,
			Reputations: reps[pk],
		})
	}
	return out, nil
}

// SendHandshake publishes a NIP-44 v2 encrypted kind:4420 event with a NIP-40 expiration tag.
func SendHandshake(ctx context.Context, c *Client, id *identity.Identity, peerPubKeyHex string, payload HandshakePayload) (*Event, error) {
	if payload.JobID == "" {
		return nil, errors.New("handshake job_id must not be empty")
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	ct, err := EncryptNIP44(id, peerPubKeyHex, string(plain))
	if err != nil {
		return nil, err
	}
	exp := strconv.FormatInt(time.Now().Add(DefaultHandshakeTTL).Unix(), 10)
	ev := &Event{
		Kind: KindHandshake,
		Tags: [][]string{
			{"p", peerPubKeyHex},
			{"expiration", exp},
		},
		Content: ct,
	}
	if err := ev.Sign(id); err != nil {
		return nil, err
	}
	if _, err := c.Publish(ctx, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// DecryptHandshake verifies signature and NIP-40 expiration before decrypting NIP-44 content.
func DecryptHandshake(id *identity.Identity, ev *Event) (HandshakePayload, error) {
	if ev.Kind != KindHandshake {
		return HandshakePayload{}, fmt.Errorf("unexpected handshake kind %d", ev.Kind)
	}
	if err := ev.Verify(); err != nil {
		return HandshakePayload{}, err
	}
	if ev.IsExpired(time.Now()) {
		return HandshakePayload{}, errors.New("handshake event expired")
	}
	plain, err := DecryptNIP44(id, ev.PubKey, ev.Content)
	if err != nil {
		return HandshakePayload{}, err
	}
	var p HandshakePayload
	if err := json.Unmarshal([]byte(plain), &p); err != nil {
		return HandshakePayload{}, err
	}
	return p, nil
}

// PublishReputation publishes a NIP-85 kind:30382 trust assertion with valid tags (no non-hex e tags).
func PublishReputation(ctx context.Context, c *Client, id *identity.Identity, targetPubKeyHex, jobID string, rating int, comment string) (*Event, error) {
	if rating < 1 || rating > 5 {
		return nil, errors.New("rating must be between 1 and 5")
	}
	if jobID == "" {
		return nil, errors.New("job_id must not be empty")
	}
	ev := &Event{
		Kind: KindReputation,
		Tags: [][]string{
			{"d", targetPubKeyHex + ":" + jobID},
			{"p", targetPubKeyHex},
			{"job_id", jobID},
			{"rating", strconv.Itoa(rating)},
		},
		Content: comment,
	}
	if err := ev.Sign(id); err != nil {
		return nil, err
	}
	if _, err := c.Publish(ctx, ev); err != nil {
		return nil, err
	}
	return ev, nil
}
