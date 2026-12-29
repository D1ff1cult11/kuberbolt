package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/guardrails"
	"github.com/devlup-labs/kuberbolt/internal/l402"
	"github.com/devlup-labs/kuberbolt/internal/ledger"
	"github.com/devlup-labs/kuberbolt/internal/ln"
)

// ClientRunner executes outgoing paid jobs through the local guardrails and Lightning wallet.
type ClientRunner struct {
	HTTP   *http.Client
	LN     ln.Client
	Ledger *ledger.Store
	Policy guardrails.Policy
	PubKey string
}

type ExecuteRequest struct {
	Endpoint        string
	JobID           string
	Counterparty    string
	ListedPriceSats int64
	AvgRating       float64
	ReviewCount     int
	Input           string
	DryRun          bool
}

type ExecuteResult struct {
	JobID      string `json:"job_id"`
	Status     string `json:"status"`
	AmountSats int64  `json:"amount_sats"`
	Output     string `json:"output,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
}

func (c *ClientRunner) ExecuteJob(ctx context.Context, req ExecuteRequest) (ExecuteResult, error) {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	url := strings.TrimRight(req.Endpoint, "/") + "/v1/job"
	bodyBytes, err := json.Marshal(JobRequest{
		JobID:       req.JobID,
		Input:       req.Input,
		BuyerPubKey: c.PubKey,
	})
	if err != nil {
		return ExecuteResult{}, err
	}

	// Step 1: initial unauthenticated request -> expect 402 challenge.
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return ExecuteResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return ExecuteResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		var jr JobResponse
		if err := json.NewDecoder(resp.Body).Decode(&jr); err != nil {
			return ExecuteResult{}, err
		}
		return ExecuteResult{JobID: jr.JobID, Status: jr.Status, Output: jr.Output}, nil
	}
	if resp.StatusCode != http.StatusPaymentRequired {
		return ExecuteResult{}, fmt.Errorf("expected HTTP 402 challenge, got %d", resp.StatusCode)
	}

	var chal ChallengeResponse
	if err := json.NewDecoder(resp.Body).Decode(&chal); err != nil {
		return ExecuteResult{}, err
	}

	// Step 2: enforce non-overrideable local payment guardrails before touching wallet.
	if err := guardrails.Check(c.Ledger, c.Policy, guardrails.PaymentRequest{
		JobID:           req.JobID,
		Counterparty:    req.Counterparty,
		ListedPriceSats: req.ListedPriceSats,
		InvoiceSats:     chal.AmountSats,
		HoldTimeoutSecs: chal.HoldTimeoutSecs,
		AvgRating:       req.AvgRating,
		ReviewCount:     req.ReviewCount,
	}); err != nil {
		return ExecuteResult{}, err
	}

	if req.DryRun {
		return ExecuteResult{
			JobID:      req.JobID,
			Status:     "dry_run_ok",
			AmountSats: chal.AmountSats,
			DryRun:     true,
		}, nil
	}

	// Step 3: record pending spend, lock funds via HODL invoice, retry with L402 proof.
	if err := c.Ledger.RecordJob(ledger.Job{
		JobID:        req.JobID,
		Counterparty: req.Counterparty,
		Direction:    "outgoing",
		AmountSats:   chal.AmountSats,
		PaymentHash:  chal.PaymentHash,
		Status:       ledger.StatusPending,
	}); err != nil {
		return ExecuteResult{}, err
	}

	receipt, err := c.LN.PayHoldInvoice(ctx, chal.Invoice, c.Policy.MaxRoutingFeeSats)
	if err != nil {
		_ = c.Ledger.UpdateJobStatus(req.JobID, ledger.StatusCancelled, "pay_failed")
		return ExecuteResult{}, err
	}

	retryReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return ExecuteResult{}, err
	}
	retryReq.Header.Set("Content-Type", "application/json")
	retryReq.Header.Set("Authorization", l402.FormatHeader(chal.Macaroon, receipt.Preimage))
	retryResp, err := httpClient.Do(retryReq)
	if err != nil {
		_ = c.Ledger.UpdateJobStatus(req.JobID, ledger.StatusCancelled, "retry_network_error")
		_ = c.Ledger.RecordPeerFailure(req.Counterparty, time.Now())
		return ExecuteResult{}, err
	}
	defer retryResp.Body.Close()

	if retryResp.StatusCode != http.StatusOK {
		_ = c.Ledger.UpdateJobStatus(req.JobID, ledger.StatusCancelled, fmt.Sprintf("provider_http_%d", retryResp.StatusCode))
		_ = c.Ledger.RecordPeerFailure(req.Counterparty, time.Now())
		return ExecuteResult{}, errors.New("provider failed to fulfill job; hold invoice cancelled")
	}

	var jr JobResponse
	if err := json.NewDecoder(retryResp.Body).Decode(&jr); err != nil {
		return ExecuteResult{}, err
	}
	_ = c.Ledger.UpdateJobStatus(req.JobID, ledger.StatusSettled, "ok")
	_ = c.Ledger.ResetPeerFailures(req.Counterparty)
	return ExecuteResult{
		JobID:      jr.JobID,
		Status:     ledger.StatusSettled,
		AmountSats: chal.AmountSats,
		Output:     jr.Output,
	}, nil
}
