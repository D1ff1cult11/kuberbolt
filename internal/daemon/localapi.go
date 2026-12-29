package daemon

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/devlup-labs/kuberbolt/internal/identity"
	"github.com/devlup-labs/kuberbolt/internal/ledger"
	"github.com/devlup-labs/kuberbolt/internal/nostr"
	"github.com/devlup-labs/kuberbolt/internal/scoring"
)

// LocalAPI exposes safe, localhost-only tool endpoints for an AI agent runtime.
// It never exposes nsec, Lightning macaroons, L402 tokens, preimages, or raw peer endpoints.
type LocalAPI struct {
	BearerToken string
	Identity    *identity.Identity
	Nostr       *nostr.Client
	Ledger      *ledger.Store
	Runner      *ClientRunner
}

func (a *LocalAPI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/discover", a.auth(a.handleDiscover))
	mux.HandleFunc("POST /v1/execute", a.auth(a.handleExecute))
	mux.HandleFunc("POST /v1/feedback", a.auth(a.handleFeedback))
	mux.HandleFunc("GET /v1/ledger", a.auth(a.handleLedger))
	return mux
}

func (a *LocalAPI) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.BearerToken != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(a.BearerToken)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
		}
		next(w, r)
	}
}

func (a *LocalAPI) handleDiscover(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Category     string `json:"category"`
		MaxPriceSats int64  `json:"max_price_sats"`
		Limit        int    `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Category == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "category required"})
		return
	}
	providers, err := nostr.DiscoverProviders(r.Context(), a.Nostr, req.Category, req.MaxPriceSats, req.Limit)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	ranked := scoring.Rank(providers, scoring.Options{MaxPriceSats: req.MaxPriceSats})
	writeJSON(w, http.StatusOK, map[string]any{"providers": ranked})
}

func (a *LocalAPI) handleExecute(w http.ResponseWriter, r *http.Request) {
	var req ExecuteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Endpoint == "" || req.JobID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "endpoint and job_id required"})
		return
	}
	res, err := a.Runner.ExecuteJob(r.Context(), req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *LocalAPI) handleFeedback(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetPubKey string `json:"target_pubkey"`
		JobID        string `json:"job_id"`
		Rating       int    `json:"rating"`
		Comment      string `json:"comment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid feedback body"})
		return
	}
	ev, err := nostr.PublishReputation(r.Context(), a.Nostr, a.Identity, req.TargetPubKey, req.JobID, req.Rating, req.Comment)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"event_id": ev.ID, "status": "published"})
}

func (a *LocalAPI) handleLedger(w http.ResponseWriter, r *http.Request) {
	jobs, err := a.Ledger.ListJobs(50)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}
