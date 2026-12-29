package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/l402"
	"github.com/devlup-labs/kuberbolt/internal/ledger"
	"github.com/devlup-labs/kuberbolt/internal/ln"
)

type JobRequest struct {
	JobID       string `json:"job_id"`
	Input       string `json:"input"`
	BuyerPubKey string `json:"buyer_pubkey,omitempty"`
}

type ChallengeResponse struct {
	JobID           string `json:"job_id"`
	AmountSats      int64  `json:"amount_sats"`
	PaymentHash     string `json:"payment_hash"`
	HoldTimeoutSecs int64  `json:"hold_timeout_secs"`
	Invoice         string `json:"invoice"`
	Macaroon        string `json:"macaroon"`
}

type JobResponse struct {
	JobID  string `json:"job_id"`
	Status string `json:"status"`
	Output string `json:"output"`
}

// ComputeFunc runs the merchant AI service for a paid, held job.
type ComputeFunc func(ctx context.Context, input string) (string, error)

// Gateway is the merchant pod's HTTP/JSON + L402 server enforcing HODL escrow.
type Gateway struct {
	Secret      []byte
	LN          ln.Client
	Ledger      *ledger.Store
	PriceSats   int64
	HoldTimeout time.Duration
	Compute     ComputeFunc

	mu      sync.Mutex
	results map[string]JobResponse // ponytail: in-memory idempotency cache; persist output in SQLite if needed across restarts
}

func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/job", g.handleJob)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return mux
}

func (g *Gateway) handleJob(w http.ResponseWriter, r *http.Request) {
	var req JobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.JobID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid job request"})
		return
	}

	// Idempotency: return cached output if this job already settled.
	g.mu.Lock()
	if prev, ok := g.results[req.JobID]; ok {
		g.mu.Unlock()
		writeJSON(w, http.StatusOK, prev)
		return
	}
	g.mu.Unlock()

	holdTimeout := g.HoldTimeout
	if holdTimeout <= 0 {
		holdTimeout = 120 * time.Second
	}

	token, preimage, hasAuth := l402.ParseHeader(r.Header.Get("Authorization"))
	if !hasAuth {
		inv, err := g.LN.AddHoldInvoice(r.Context(), g.PriceSats, req.JobID, holdTimeout)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create hold invoice"})
			return
		}
		mac, err := l402.Mint(g.Secret, l402.Claims{
			JobID:       req.JobID,
			PaymentHash: inv.PaymentHash,
			AmountSats:  inv.AmountSats,
			ExpiresAt:   inv.ExpiresAt.Unix(),
		})
		if err != nil {
			_ = g.LN.CancelInvoice(r.Context(), inv.PaymentHash)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to mint token"})
			return
		}
		_ = g.Ledger.RecordJob(ledger.Job{
			JobID:        req.JobID,
			Counterparty: req.BuyerPubKey,
			Direction:    "incoming",
			AmountSats:   inv.AmountSats,
			PaymentHash:  inv.PaymentHash,
			Status:       ledger.StatusPending,
		})
		w.Header().Set("WWW-Authenticate", l402.ChallengeHeader(mac, inv.Invoice))
		writeJSON(w, http.StatusPaymentRequired, ChallengeResponse{
			JobID:           req.JobID,
			AmountSats:      inv.AmountSats,
			PaymentHash:     inv.PaymentHash,
			HoldTimeoutSecs: int64(holdTimeout.Seconds()),
			Invoice:         inv.Invoice,
			Macaroon:        mac,
		})
		return
	}

	claims, err := l402.Verify(g.Secret, token, preimage, time.Now())
	if err != nil || claims.JobID != req.JobID {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid L402 credentials"})
		return
	}
	state, err := g.LN.GetInvoiceState(r.Context(), claims.PaymentHash)
	if err != nil || state != ln.InvoiceAccepted {
		writeJSON(w, http.StatusPaymentRequired, map[string]string{"error": "hold invoice not accepted"})
		return
	}

	computeCtx, cancel := context.WithTimeout(r.Context(), holdTimeout)
	defer cancel()
	output, err := g.Compute(computeCtx, req.Input)
	if err != nil {
		_ = g.LN.CancelInvoice(r.Context(), claims.PaymentHash)
		_ = g.Ledger.UpdateJobStatus(req.JobID, ledger.StatusCancelled, "compute_failed")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "compute failed; hold invoice cancelled"})
		return
	}
	if err := g.LN.SettleInvoice(r.Context(), claims.PaymentHash); err != nil {
		_ = g.LN.CancelInvoice(r.Context(), claims.PaymentHash)
		_ = g.Ledger.UpdateJobStatus(req.JobID, ledger.StatusCancelled, "settle_failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to settle invoice"})
		return
	}
	_ = g.Ledger.UpdateJobStatus(req.JobID, ledger.StatusSettled, "ok")

	resp := JobResponse{JobID: req.JobID, Status: ledger.StatusSettled, Output: output}
	g.mu.Lock()
	if g.results == nil {
		g.results = make(map[string]JobResponse)
	}
	g.results[req.JobID] = resp
	g.mu.Unlock()
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
