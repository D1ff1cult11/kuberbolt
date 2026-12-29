package guardrails

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/ledger"
)

func openTestStore(t *testing.T) *ledger.Store {
	t.Helper()
	s, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestGuardrailsEnforceRules(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	pol := DefaultPolicy()
	pol.ApprovalThresholdSats = 300

	base := PaymentRequest{
		JobID:            "ok-1",
		Counterparty:     "peer-good",
		ListedPriceSats:  100,
		InvoiceSats:      100,
		EstimatedFeeSats: 2,
		HoldTimeoutSecs:  120,
		Now:              now,
	}
	if err := Check(store, pol, base); err != nil {
		t.Fatalf("expected valid payment to pass, got %v", err)
	}

	// Price slippage check (bait-and-switch invoice)
	slip := base
	slip.JobID = "slip-1"
	slip.InvoiceSats = 120
	if err := Check(store, pol, slip); err == nil || !strings.Contains(err.Error(), "price_slippage") {
		t.Fatalf("expected price_slippage error, got %v", err)
	}

	// Human approval threshold
	big := base
	big.JobID = "big-1"
	big.ListedPriceSats = 400
	big.InvoiceSats = 400
	if err := Check(store, pol, big); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("expected ErrApprovalRequired, got %v", err)
	}

	// Duplicate job_id rejected (from big-1 audit row)
	if err := Check(store, pol, big); err == nil || !strings.Contains(err.Error(), "duplicate_job_id") {
		t.Fatalf("expected duplicate_job_id error, got %v", err)
	}

	// Kill switch blocks everything
	if err := store.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	pausedReq := base
	pausedReq.JobID = "paused-1"
	if err := Check(store, pol, pausedReq); err == nil || !strings.Contains(err.Error(), "kill_switch_paused") {
		t.Fatalf("expected kill_switch_paused error, got %v", err)
	}
}

func TestGuardrailsHourlyAndInFlightCaps(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	pol := DefaultPolicy()
	pol.MaxPerHourSats = 250
	pol.MaxInFlightSats = 150

	_ = store.RecordJob(ledger.Job{
		JobID: "inflight-1", Counterparty: "p", Direction: "outgoing",
		AmountSats: 120, Status: ledger.StatusPending, CreatedAt: now.Unix(),
	})

	req := PaymentRequest{
		JobID: "inflight-2", Counterparty: "p", ListedPriceSats: 50,
		InvoiceSats: 50, EstimatedFeeSats: 1, HoldTimeoutSecs: 60, Now: now,
	}
	if err := Check(store, pol, req); err == nil || !strings.Contains(err.Error(), "exceeds_in_flight_limit") {
		t.Fatalf("expected exceeds_in_flight_limit, got %v", err)
	}
}
