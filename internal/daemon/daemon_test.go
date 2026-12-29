package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/guardrails"
	"github.com/devlup-labs/kuberbolt/internal/ledger"
	"github.com/devlup-labs/kuberbolt/internal/ln"
)

func openDB(t *testing.T, name string) *ledger.Store {
	t.Helper()
	s, err := ledger.Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestEndToEndL402HODLFlows(t *testing.T) {
	sharedLN := ln.NewMock()
	merchantDB := openDB(t, "merchant.db")
	clientDB := openDB(t, "client.db")

	gw := &Gateway{
		Secret:      []byte("merchant-hmac-secret"),
		LN:          sharedLN,
		Ledger:      merchantDB,
		PriceSats:   50,
		HoldTimeout: 60 * time.Second,
		Compute: func(_ context.Context, input string) (string, error) {
			if input == "FAIL" {
				return "", errors.New("boom")
			}
			return "processed:" + input, nil
		},
	}
	srv := httptest.NewServer(gw.Handler())
	defer srv.Close()

	runner := &ClientRunner{
		LN:     sharedLN,
		Ledger: clientDB,
		Policy: guardrails.DefaultPolicy(),
		PubKey: "buyer-pk",
	}

	// 1. Dry run validates guardrails without paying or recording a spend.
	dry, err := runner.ExecuteJob(context.Background(), ExecuteRequest{
		Endpoint: srv.URL, JobID: "dry-1", Counterparty: "seller-pk",
		ListedPriceSats: 50, Input: "hello", DryRun: true,
	})
	if err != nil || dry.Status != "dry_run_ok" || !dry.DryRun {
		t.Fatalf("dry run failed: %+v err=%v", dry, err)
	}

	// 2. Happy path: 402 -> guardrails -> lock -> compute -> settle -> both ledgers settled.
	res, err := runner.ExecuteJob(context.Background(), ExecuteRequest{
		Endpoint: srv.URL, JobID: "job-ok", Counterparty: "seller-pk",
		ListedPriceSats: 50, Input: "hello",
	})
	if err != nil || res.Output != "processed:hello" || res.Status != ledger.StatusSettled {
		t.Fatalf("happy path failed: %+v err=%v", res, err)
	}
	mJobs, _ := merchantDB.ListJobs(10)
	cJobs, _ := clientDB.ListJobs(10)
	if len(mJobs) == 0 || mJobs[0].Status != ledger.StatusSettled || cJobs[0].Status != ledger.StatusSettled {
		t.Fatalf("expected both ledgers settled: merchant=%+v client=%+v", mJobs, cJobs)
	}

	// 3. Failure path: compute error cancels HODL invoice and updates both ledgers.
	_, err = runner.ExecuteJob(context.Background(), ExecuteRequest{
		Endpoint: srv.URL, JobID: "job-fail", Counterparty: "seller-pk",
		ListedPriceSats: 50, Input: "FAIL",
	})
	if err == nil {
		t.Fatal("expected compute failure to return error")
	}
	mJobs, _ = merchantDB.ListJobs(1)
	if mJobs[0].Status != ledger.StatusCancelled {
		t.Fatalf("expected merchant job cancelled, got %s", mJobs[0].Status)
	}

	// 4. Guardrail slippage block (listed 10 sats, merchant demands 50 sats).
	_, err = runner.ExecuteJob(context.Background(), ExecuteRequest{
		Endpoint: srv.URL, JobID: "job-slip", Counterparty: "seller-pk",
		ListedPriceSats: 10, Input: "hello",
	})
	if err == nil || !strings.Contains(err.Error(), "price_slippage") {
		t.Fatalf("expected price_slippage block, got %v", err)
	}

	// 5. Local API bearer token enforcement.
	api := &LocalAPI{BearerToken: "secret-tok", Ledger: clientDB}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/ledger", nil)
	api.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/ledger", nil)
	req.Header.Set("Authorization", "Bearer secret-tok")
	api.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with bearer token, got %d", rec.Code)
	}
}
