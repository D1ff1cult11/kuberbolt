package nostr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/identity"
	"github.com/gorilla/websocket"
)

// startMockRelay runs a minimal in-memory NIP-01 relay over WebSocket for unit tests.
func startMockRelay(t *testing.T) (string, func()) {
	t.Helper()
	var mu sync.Mutex
	var events []*Event
	upgrader := websocket.Upgrader{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var arr []json.RawMessage
			if err := json.Unmarshal(data, &arr); err != nil || len(arr) < 2 {
				continue
			}
			var typ string
			_ = json.Unmarshal(arr[0], &typ)
			switch typ {
			case "EVENT":
				var ev Event
				if json.Unmarshal(arr[1], &ev) != nil || ev.Verify() != nil {
					_ = conn.WriteJSON([]any{"OK", ev.ID, false, "invalid"})
					continue
				}
				mu.Lock()
				events = append(events, &ev)
				mu.Unlock()
				_ = conn.WriteJSON([]any{"OK", ev.ID, true, ""})
			case "REQ":
				if len(arr) < 3 {
					continue
				}
				var subID string
				var f Filter
				_ = json.Unmarshal(arr[1], &subID)
				_ = json.Unmarshal(arr[2], &f)
				mu.Lock()
				for _, ev := range events {
					if matchesFilter(ev, f) {
						_ = conn.WriteJSON([]any{"EVENT", subID, ev})
					}
				}
				mu.Unlock()
				_ = conn.WriteJSON([]any{"EOSE", subID})
			}
		}
	}))
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	return wsURL, srv.Close
}

func matchesFilter(ev *Event, f Filter) bool {
	if len(f.Kinds) > 0 && !containsInt(f.Kinds, ev.Kind) {
		return false
	}
	if len(f.Authors) > 0 && !containsStr(f.Authors, ev.PubKey) {
		return false
	}
	if len(f.TagT) > 0 && !hasTagMatch(ev, "t", f.TagT) {
		return false
	}
	if len(f.TagP) > 0 && !hasTagMatch(ev, "p", f.TagP) {
		return false
	}
	return true
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func hasTagMatch(ev *Event, key string, vals []string) bool {
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == key && containsStr(vals, tag[1]) {
			return true
		}
	}
	return false
}

func TestSignVerifyAndNIP44(t *testing.T) {
	alice, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer alice.Zero()
	bob, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer bob.Zero()

	ev := &Event{Kind: KindProfile, Content: `{"name":"alice"}`}
	if err := ev.Sign(alice); err != nil {
		t.Fatal(err)
	}
	if err := ev.Verify(); err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	ev.Content = `{"name":"tampered"}`
	if err := ev.Verify(); err == nil {
		t.Fatal("expected tampered event to fail verification")
	}

	ct, err := EncryptNIP44(alice, bob.PubKeyHex(), `{"action":"resolve_endpoint","job_id":"j1"}`)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := DecryptNIP44(bob, alice.PubKeyHex(), ct)
	if err != nil {
		t.Fatalf("DecryptNIP44 failed: %v", err)
	}
	if plain != `{"action":"resolve_endpoint","job_id":"j1"}` {
		t.Fatalf("unexpected plaintext: %s", plain)
	}
	if _, err := DecryptNIP44(bob, alice.PubKeyHex(), ct[:len(ct)-2]+"AA"); err == nil {
		t.Fatal("expected tampered NIP-44 payload to fail MAC")
	}
}

func TestDiscoveryHandshakeAndNIP85OverMockRelay(t *testing.T) {
	wsURL, closeSrv := startMockRelay(t)
	defer closeSrv()

	buyer, _ := identity.Generate()
	defer buyer.Zero()
	seller, _ := identity.Generate()
	defer seller.Zero()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := NewClient([]string{wsURL})

	if _, err := PublishProfile(ctx, client, seller, Profile{Name: "GPU Node"}); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishListing(ctx, client, seller, ServiceListing{
		ServiceName: "YOLOv9 Inference",
		Category:    "Video_Analysis",
		PriceSats:   50,
		PriceUnit:   "per_request",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishReputation(ctx, client, buyer, seller.PubKeyHex(), "job-001", 5, "fast and accurate"); err != nil {
		t.Fatal(err)
	}

	providers, err := DiscoverProviders(ctx, client, "video-analysis", 100, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(providers) != 1 {
		t.Fatalf("expected 1 provider, got %d", len(providers))
	}
	p := providers[0]
	if p.PubKey != seller.PubKeyHex() || p.Profile.Name != "GPU Node" || len(p.Reputations) != 1 || p.Reputations[0].Rating != 5 {
		t.Fatalf("unexpected provider data: %+v", p)
	}

	// Price filter excludes expensive listing
	filtered, err := DiscoverProviders(ctx, client, "video-analysis", 10, 20)
	if err != nil || len(filtered) != 0 {
		t.Fatalf("expected 0 providers under 10 sats, got %d (err=%v)", len(filtered), err)
	}

	// NIP-44 + NIP-40 handshake round-trip
	sent, err := SendHandshake(ctx, client, buyer, seller.PubKeyHex(), HandshakePayload{
		Action: "resolve_endpoint",
		JobID:  "job-42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent.Kind != KindHandshake || sent.TagValue("expiration") == "" {
		t.Fatalf("expected kind:%d with NIP-40 expiration tag, got kind=%d tags=%v", KindHandshake, sent.Kind, sent.Tags)
	}
	gotEvs, err := client.Query(ctx, Filter{Kinds: []int{KindHandshake}, TagP: []string{seller.PubKeyHex()}})
	if err != nil || len(gotEvs) != 1 {
		t.Fatalf("expected 1 handshake event, got %d (err=%v)", len(gotEvs), err)
	}
	payload, err := DecryptHandshake(seller, gotEvs[0])
	if err != nil || payload.JobID != "job-42" || payload.Action != "resolve_endpoint" {
		t.Fatalf("unexpected handshake payload: %+v (err=%v)", payload, err)
	}

	// Expired NIP-40 handshake is rejected locally
	expired := &Event{
		Kind:    KindHandshake,
		Tags:    [][]string{{"p", seller.PubKeyHex()}, {"expiration", strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)}},
		Content: sent.Content,
	}
	if err := expired.Sign(buyer); err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptHandshake(seller, expired); err == nil {
		t.Fatal("expected expired NIP-40 handshake to be rejected")
	}
}
