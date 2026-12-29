package guardrails

import (
	"errors"
	"fmt"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/ledger"
)

var ErrApprovalRequired = errors.New("human approval required")

// Policy defines non-overrideable spending limits enforced in Go before any PayInvoice call.
type Policy struct {
	MaxPerJobSats         int64
	MaxPerHourSats        int64
	MaxPerDaySats         int64
	MaxInFlightSats       int64
	MaxRoutingFeeSats     int64
	MaxSlippagePct        float64 // e.g. 0.05 = allow invoice up to 5% above listing price
	MaxHoldSecs           int64
	MinRating             float64
	MinReviews            int
	ApprovalThresholdSats int64 // 0 disables approval gate
}

func DefaultPolicy() Policy {
	return Policy{
		MaxPerJobSats:         500,
		MaxPerHourSats:        2000,
		MaxPerDaySats:         10000,
		MaxInFlightSats:       1000,
		MaxRoutingFeeSats:     10,
		MaxSlippagePct:        0.05,
		MaxHoldSecs:           180,
		ApprovalThresholdSats: 2000,
	}
}

type PaymentRequest struct {
	JobID            string
	Counterparty     string
	ListedPriceSats  int64
	InvoiceSats      int64
	EstimatedFeeSats int64
	HoldTimeoutSecs  int64
	AvgRating        float64
	ReviewCount      int
	Now              time.Time
}

// Check validates every guardrail against the local SQLite ledger.
// On rejection, it records an audit entry (status=rejected_by_guardrail or approval_required) and returns an error.
func Check(store *ledger.Store, p Policy, req PaymentRequest) error {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	reject := func(status, reason string) error {
		_ = store.RecordJob(ledger.Job{
			JobID:        req.JobID,
			Counterparty: req.Counterparty,
			Direction:    "outgoing",
			AmountSats:   req.InvoiceSats,
			Status:       status,
			Reason:       reason,
			CreatedAt:    now.Unix(),
		})
		if status == ledger.StatusApprovalRequired {
			return fmt.Errorf("%w: %s", ErrApprovalRequired, reason)
		}
		return fmt.Errorf("guardrail rejected payment: %s", reason)
	}

	if paused, err := store.IsPaused(); err != nil {
		return err
	} else if paused {
		return reject(ledger.StatusRejectedByGuardrail, "kill_switch_paused")
	}

	if req.JobID == "" {
		return errors.New("guardrail rejected payment: missing_job_id")
	}
	if exists, err := store.HasJob(req.JobID); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("guardrail rejected payment: duplicate_job_id")
	}

	rule, err := store.GetPeerRule(req.Counterparty)
	if err != nil {
		return err
	}
	if rule.Status == "blocked" {
		return reject(ledger.StatusRejectedByGuardrail, "peer_blocked")
	}
	if rule.QuarantinedUntil > now.Unix() {
		return reject(ledger.StatusRejectedByGuardrail, "peer_quarantined")
	}

	if req.InvoiceSats <= 0 {
		return reject(ledger.StatusRejectedByGuardrail, "invalid_amount")
	}
	if p.MaxPerJobSats > 0 && req.InvoiceSats > p.MaxPerJobSats {
		return reject(ledger.StatusRejectedByGuardrail, fmt.Sprintf("exceeds_per_job_cap(%d>%d)", req.InvoiceSats, p.MaxPerJobSats))
	}
	if req.ListedPriceSats > 0 {
		maxAllowed := int64(float64(req.ListedPriceSats) * (1.0 + p.MaxSlippagePct))
		if req.InvoiceSats > maxAllowed {
			return reject(ledger.StatusRejectedByGuardrail, fmt.Sprintf("price_slippage(%d>%d)", req.InvoiceSats, maxAllowed))
		}
	}
	if p.MaxRoutingFeeSats > 0 && req.EstimatedFeeSats > p.MaxRoutingFeeSats {
		return reject(ledger.StatusRejectedByGuardrail, fmt.Sprintf("exceeds_fee_cap(%d>%d)", req.EstimatedFeeSats, p.MaxRoutingFeeSats))
	}
	if p.MaxHoldSecs > 0 && req.HoldTimeoutSecs > p.MaxHoldSecs {
		return reject(ledger.StatusRejectedByGuardrail, fmt.Sprintf("hold_timeout_too_long(%d>%d)", req.HoldTimeoutSecs, p.MaxHoldSecs))
	}
	if p.MinReviews > 0 && req.ReviewCount < p.MinReviews {
		return reject(ledger.StatusRejectedByGuardrail, "insufficient_reviews")
	}
	if p.MinRating > 0 && req.AvgRating < p.MinRating {
		return reject(ledger.StatusRejectedByGuardrail, "rating_below_minimum")
	}

	if p.MaxPerHourSats > 0 {
		spent, err := store.SumSpendSince(now.Add(-time.Hour).Unix())
		if err != nil {
			return err
		}
		if spent+req.InvoiceSats > p.MaxPerHourSats {
			return reject(ledger.StatusRejectedByGuardrail, "exceeds_hourly_cap")
		}
	}
	if p.MaxPerDaySats > 0 {
		spent, err := store.SumSpendSince(now.Add(-24 * time.Hour).Unix())
		if err != nil {
			return err
		}
		if spent+req.InvoiceSats > p.MaxPerDaySats {
			return reject(ledger.StatusRejectedByGuardrail, "exceeds_daily_cap")
		}
	}
	if p.MaxInFlightSats > 0 {
		locked, err := store.SumInFlight()
		if err != nil {
			return err
		}
		if locked+req.InvoiceSats > p.MaxInFlightSats {
			return reject(ledger.StatusRejectedByGuardrail, "exceeds_in_flight_limit")
		}
	}

	if p.ApprovalThresholdSats > 0 && req.InvoiceSats > p.ApprovalThresholdSats {
		return reject(ledger.StatusApprovalRequired, fmt.Sprintf("amount_above_approval_threshold(%d>%d)", req.InvoiceSats, p.ApprovalThresholdSats))
	}
	return nil
}
