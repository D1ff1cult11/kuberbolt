package nostr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/devlup-labs/kuberbolt/internal/identity"
)

const (
	KindProfile        = 0     // NIP-01 metadata
	KindServiceListing = 31990 // NIP-89 parameterized replaceable service listing
	KindHandshake      = 4420  // Regular stored kind + NIP-44 v2 + NIP-40 expiration
	KindReputation     = 30382 // NIP-85 parameterized replaceable trust assertion

	DefaultHandshakeTTL = 5 * time.Minute
)

// Event is a NIP-01 Nostr event.
type Event struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig"`
}

// Filter is a NIP-01 REQ filter.
type Filter struct {
	IDs     []string `json:"ids,omitempty"`
	Authors []string `json:"authors,omitempty"`
	Kinds   []int    `json:"kinds,omitempty"`
	Since   int64    `json:"since,omitempty"`
	Until   int64    `json:"until,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	TagT    []string `json:"#t,omitempty"`
	TagP    []string `json:"#p,omitempty"`
	TagD    []string `json:"#d,omitempty"`
}

// NormalizeTag normalizes capability hashtags consistently across publish and search.
func NormalizeTag(tag string) string {
	r := strings.NewReplacer("_", "-", " ", "-")
	return r.Replace(strings.ToLower(strings.TrimSpace(tag)))
}

// TagValue returns the first value for a tag key, or "" if absent.
func (e *Event) TagValue(key string) string {
	for _, t := range e.Tags {
		if len(t) >= 2 && t[0] == key {
			return t[1]
		}
	}
	return ""
}

// IsExpired reports whether a NIP-40 expiration tag is present and in the past.
func (e *Event) IsExpired(now time.Time) bool {
	raw := e.TagValue("expiration")
	if raw == "" {
		return false
	}
	exp, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return true
	}
	return now.Unix() >= exp
}

func (e *Event) serializeIDHash() ([]byte, error) {
	tags := e.Tags
	if tags == nil {
		tags = [][]string{}
	}
	b, err := json.Marshal([]any{0, e.PubKey, e.CreatedAt, e.Kind, tags, e.Content})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	return sum[:], nil
}

// Sign populates PubKey, CreatedAt (if zero), ID, and Sig using the local identity.
func (e *Event) Sign(id *identity.Identity) error {
	e.PubKey = id.PubKeyHex()
	if e.CreatedAt == 0 {
		e.CreatedAt = time.Now().Unix()
	}
	if e.Tags == nil {
		e.Tags = [][]string{}
	}
	hash, err := e.serializeIDHash()
	if err != nil {
		return err
	}
	e.ID = hex.EncodeToString(hash)
	sig, err := id.SignBIP340(hash)
	if err != nil {
		return err
	}
	e.Sig = sig
	return nil
}

// Verify checks the NIP-01 ID hash and BIP-340 Schnorr signature.
func (e *Event) Verify() error {
	hash, err := e.serializeIDHash()
	if err != nil {
		return err
	}
	if hex.EncodeToString(hash) != e.ID {
		return errors.New("event id mismatch")
	}
	pkBytes, err := hex.DecodeString(e.PubKey)
	if err != nil || len(pkBytes) != 32 {
		return errors.New("invalid pubkey")
	}
	pk, err := schnorr.ParsePubKey(pkBytes)
	if err != nil {
		return fmt.Errorf("parse pubkey: %w", err)
	}
	sigBytes, err := hex.DecodeString(e.Sig)
	if err != nil || len(sigBytes) != 64 {
		return errors.New("invalid signature length")
	}
	sig, err := schnorr.ParseSignature(sigBytes)
	if err != nil {
		return fmt.Errorf("parse signature: %w", err)
	}
	if !sig.Verify(hash, pk) {
		return errors.New("invalid signature")
	}
	return nil
}
