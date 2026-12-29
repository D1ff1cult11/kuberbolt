package nostr

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Client connects directly to one or more Nostr relays over WebSocket.
// ponytail: opens a conn per op instead of long-lived auto-reconnect pool; upgrade in daemon phase if needed.
type Client struct {
	relays  []string
	timeout time.Duration
}

func NewClient(relays []string) *Client {
	return &Client{relays: relays, timeout: 8 * time.Second}
}

func newSubID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Publish sends a signed event to every configured relay and succeeds if at least one accepts it.
func (c *Client) Publish(ctx context.Context, ev *Event) (int, error) {
	if len(c.relays) == 0 {
		return 0, errors.New("no relays configured")
	}
	msg, err := json.Marshal([]any{"EVENT", ev})
	if err != nil {
		return 0, err
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	accepted := 0
	var lastErr error

	for _, url := range c.relays {
		wg.Add(1)
		go func(relayURL string) {
			defer wg.Done()
			if err := c.publishOne(ctx, relayURL, ev.ID, msg); err != nil {
				mu.Lock()
				lastErr = err
				mu.Unlock()
				return
			}
			mu.Lock()
			accepted++
			mu.Unlock()
		}(url)
	}
	wg.Wait()
	if accepted == 0 {
		return 0, fmt.Errorf("no relay accepted event: %w", lastErr)
	}
	return accepted, nil
}

func (c *Client) publishOne(ctx context.Context, relayURL, eventID string, payload []byte) error {
	d := websocket.Dialer{HandshakeTimeout: c.timeout}
	conn, _, err := d.DialContext(ctx, relayURL, nil)
	if err != nil {
		return err
	}
	defer conn.Close()

	_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
	if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(c.timeout))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(data, &arr); err != nil || len(arr) < 3 {
			continue
		}
		var typ, id string
		if json.Unmarshal(arr[0], &typ) != nil || typ != "OK" {
			continue
		}
		if json.Unmarshal(arr[1], &id) != nil || id != eventID {
			continue
		}
		var ok bool
		if json.Unmarshal(arr[2], &ok) != nil || !ok {
			var reason string
			if len(arr) >= 4 {
				_ = json.Unmarshal(arr[3], &reason)
			}
			return fmt.Errorf("relay rejected event: %s", reason)
		}
		return nil
	}
}

// Query fetches matching verified, non-expired events from all relays in parallel, deduplicated by ID.
func (c *Client) Query(ctx context.Context, filter Filter) ([]*Event, error) {
	if len(c.relays) == 0 {
		return nil, errors.New("no relays configured")
	}
	subID := newSubID()
	req, err := json.Marshal([]any{"REQ", subID, filter})
	if err != nil {
		return nil, err
	}
	closeMsg, _ := json.Marshal([]any{"CLOSE", subID})

	var mu sync.Mutex
	var wg sync.WaitGroup
	seen := make(map[string]*Event)
	succeeded := 0
	var lastErr error

	for _, url := range c.relays {
		wg.Add(1)
		go func(relayURL string) {
			defer wg.Done()
			evs, err := c.queryOne(ctx, relayURL, subID, req, closeMsg)
			if err != nil {
				mu.Lock()
				lastErr = err
				mu.Unlock()
				return
			}
			mu.Lock()
			succeeded++
			for _, ev := range evs {
				if _, exists := seen[ev.ID]; !exists {
					seen[ev.ID] = ev
				}
			}
			mu.Unlock()
		}(url)
	}
	wg.Wait()
	if succeeded == 0 && len(seen) == 0 {
		return nil, fmt.Errorf("all relays failed query: %w", lastErr)
	}

	out := make([]*Event, 0, len(seen))
	for _, ev := range seen {
		out = append(out, ev)
	}
	return out, nil
}

func (c *Client) queryOne(ctx context.Context, relayURL, subID string, req, closeMsg []byte) ([]*Event, error) {
	d := websocket.Dialer{HandshakeTimeout: c.timeout}
	conn, _, err := d.DialContext(ctx, relayURL, nil)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	_ = conn.SetWriteDeadline(time.Now().Add(c.timeout))
	if err := conn.WriteMessage(websocket.TextMessage, req); err != nil {
		return nil, err
	}
	defer func() { _ = conn.WriteMessage(websocket.TextMessage, closeMsg) }()

	now := time.Now()
	var results []*Event
	_ = conn.SetReadDeadline(now.Add(c.timeout))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return results, err
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(data, &arr); err != nil || len(arr) < 2 {
			continue
		}
		var typ, sid string
		if json.Unmarshal(arr[0], &typ) != nil || json.Unmarshal(arr[1], &sid) != nil || sid != subID {
			continue
		}
		if typ == "EOSE" {
			return results, nil
		}
		if typ == "EVENT" && len(arr) >= 3 {
			var ev Event
			if err := json.Unmarshal(arr[2], &ev); err != nil {
				continue
			}
			if ev.Verify() != nil || ev.IsExpired(now) {
				continue
			}
			results = append(results, &ev)
		}
	}
}

// Subscribe holds open WebSocket subscriptions until ctx is cancelled, streaming verified events.
func (c *Client) Subscribe(ctx context.Context, filter Filter) <-chan *Event {
	ch := make(chan *Event, 64)
	var mu sync.Mutex
	seen := make(map[string]struct{})
	var wg sync.WaitGroup

	for _, url := range c.relays {
		wg.Add(1)
		go func(relayURL string) {
			defer wg.Done()
			subID := newSubID()
			req, err := json.Marshal([]any{"REQ", subID, filter})
			if err != nil {
				return
			}
			d := websocket.Dialer{HandshakeTimeout: c.timeout}
			conn, _, err := d.DialContext(ctx, relayURL, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			go func() {
				<-ctx.Done()
				_ = conn.Close()
			}()
			if err := conn.WriteMessage(websocket.TextMessage, req); err != nil {
				return
			}
			for {
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var arr []json.RawMessage
				if err := json.Unmarshal(data, &arr); err != nil || len(arr) < 3 {
					continue
				}
				var typ, sid string
				if json.Unmarshal(arr[0], &typ) != nil || typ != "EVENT" {
					continue
				}
				if json.Unmarshal(arr[1], &sid) != nil || sid != subID {
					continue
				}
				var ev Event
				if err := json.Unmarshal(arr[2], &ev); err != nil {
					continue
				}
				if ev.Verify() != nil || ev.IsExpired(time.Now()) {
					continue
				}
				mu.Lock()
				_, dup := seen[ev.ID]
				if !dup {
					seen[ev.ID] = struct{}{}
				}
				mu.Unlock()
				if !dup {
					select {
					case ch <- &ev:
					case <-ctx.Done():
						return
					}
				}
			}
		}(url)
	}
	go func() {
		wg.Wait()
		close(ch)
	}()
	return ch
}
