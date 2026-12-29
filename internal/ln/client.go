package ln

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	InvoiceOpen      = "open"
	InvoiceAccepted  = "accepted" // funds locked (HODL)
	InvoiceSettled   = "settled"
	InvoiceCancelled = "cancelled"
)

type HoldInvoice struct {
	PaymentHash string
	Invoice     string
	AmountSats  int64
	ExpiresAt   time.Time
}

type PaymentReceipt struct {
	PaymentHash string
	Preimage    string
	FeeSats     int64
}

// Client abstracts Lightning operations so unit tests use Mock while production uses LND.
type Client interface {
	AddHoldInvoice(ctx context.Context, amountSats int64, memo string, timeout time.Duration) (HoldInvoice, error)
	PayHoldInvoice(ctx context.Context, invoice string, maxFeeSats int64) (PaymentReceipt, error)
	SettleInvoice(ctx context.Context, paymentHash string) error
	CancelInvoice(ctx context.Context, paymentHash string) error
	GetInvoiceState(ctx context.Context, paymentHash string) (string, error)
}

type mockEntry struct {
	preimage    string
	paymentHash string
	amountSats  int64
	state       string
	expiresAt   time.Time
}

// Mock is a thread-safe in-memory Lightning node supporting full HODL invoice semantics.
type Mock struct {
	mu       sync.Mutex
	byHash   map[string]*mockEntry
	byBolt11 map[string]*mockEntry
}

func NewMock() *Mock {
	return &Mock{
		byHash:   make(map[string]*mockEntry),
		byBolt11: make(map[string]*mockEntry),
	}
}

func (m *Mock) AddHoldInvoice(_ context.Context, amountSats int64, _ string, timeout time.Duration) (HoldInvoice, error) {
	if amountSats <= 0 {
		return HoldInvoice{}, errors.New("amount must be positive")
	}
	var pre [32]byte
	if _, err := rand.Read(pre[:]); err != nil {
		return HoldInvoice{}, err
	}
	sum := sha256.Sum256(pre[:])
	hashHex := hex.EncodeToString(sum[:])
	bolt11 := fmt.Sprintf("lnmock%d_%s", amountSats, hashHex[:16])
	exp := time.Now().Add(timeout)

	e := &mockEntry{
		preimage:    hex.EncodeToString(pre[:]),
		paymentHash: hashHex,
		amountSats:  amountSats,
		state:       InvoiceOpen,
		expiresAt:   exp,
	}
	m.mu.Lock()
	m.byHash[hashHex] = e
	m.byBolt11[bolt11] = e
	m.mu.Unlock()
	return HoldInvoice{
		PaymentHash: hashHex,
		Invoice:     bolt11,
		AmountSats:  amountSats,
		ExpiresAt:   exp,
	}, nil
}

func (m *Mock) PayHoldInvoice(_ context.Context, invoice string, _ int64) (PaymentReceipt, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byBolt11[invoice]
	if !ok {
		return PaymentReceipt{}, errors.New("invoice not found")
	}
	if time.Now().After(e.expiresAt) {
		e.state = InvoiceCancelled
		return PaymentReceipt{}, errors.New("invoice expired")
	}
	if e.state != InvoiceOpen {
		return PaymentReceipt{}, fmt.Errorf("invoice not payable in state %s", e.state)
	}
	e.state = InvoiceAccepted
	return PaymentReceipt{
		PaymentHash: e.paymentHash,
		Preimage:    e.preimage,
		FeeSats:     1,
	}, nil
}

func (m *Mock) SettleInvoice(_ context.Context, paymentHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byHash[paymentHash]
	if !ok {
		return errors.New("invoice not found")
	}
	if e.state != InvoiceAccepted {
		return fmt.Errorf("cannot settle invoice in state %s", e.state)
	}
	e.state = InvoiceSettled
	return nil
}

func (m *Mock) CancelInvoice(_ context.Context, paymentHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byHash[paymentHash]
	if !ok {
		return errors.New("invoice not found")
	}
	if e.state == InvoiceSettled {
		return errors.New("cannot cancel settled invoice")
	}
	e.state = InvoiceCancelled
	return nil
}

func (m *Mock) GetInvoiceState(_ context.Context, paymentHash string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.byHash[paymentHash]
	if !ok {
		return "", errors.New("invoice not found")
	}
	return e.state, nil
}
