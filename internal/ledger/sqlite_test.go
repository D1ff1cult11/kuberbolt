package ledger

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLedgerLifecycleAndGuardrailQueries(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	if err := s.RecordJob(Job{
		JobID:        "job-1",
		Counterparty: "peer-a",
		Direction:    "outgoing",
		AmountSats:   120,
		Status:       StatusPending,
		CreatedAt:    now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}

	ok, err := s.HasJob("job-1")
	if err != nil || !ok {
		t.Fatalf("expected job-1 to exist, ok=%v err=%v", ok, err)
	}
	inFlight, err := s.SumInFlight()
	if err != nil || inFlight != 120 {
		t.Fatalf("expected in-flight 120, got %d (err=%v)", inFlight, err)
	}
	if err := s.UpdateJobStatus("job-1", StatusSettled, "ok"); err != nil {
		t.Fatal(err)
	}
	spent, err := s.SumSpendSince(now.Add(-time.Hour).Unix())
	if err != nil || spent != 120 {
		t.Fatalf("expected spent 120, got %d (err=%v)", spent, err)
	}
	inFlight, _ = s.SumInFlight()
	if inFlight != 0 {
		t.Fatalf("expected in-flight 0 after settle, got %d", inFlight)
	}

	first, err := s.MarkRequestSeen("ev-1", "peer-a", "job-1")
	if err != nil || !first {
		t.Fatalf("expected first seen true, got %v (err=%v)", first, err)
	}
	second, err := s.MarkRequestSeen("ev-1", "peer-a", "job-1")
	if err != nil || second {
		t.Fatalf("expected duplicate seen false, got %v (err=%v)", second, err)
	}

	for i := 0; i < 3; i++ {
		if err := s.RecordPeerFailure("peer-bad", now); err != nil {
			t.Fatal(err)
		}
	}
	rule, err := s.GetPeerRule("peer-bad")
	if err != nil || rule.QuarantinedUntil <= now.Unix() {
		t.Fatalf("expected peer-bad quarantined after 3 failures, got %+v (err=%v)", rule, err)
	}

	if err := s.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	if paused, err := s.IsPaused(); err != nil || !paused {
		t.Fatalf("expected paused=true, got %v (err=%v)", paused, err)
	}
}
