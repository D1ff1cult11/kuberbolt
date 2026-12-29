package l402

import (
	"context"
	"testing"
	"time"

	"github.com/devlup-labs/kuberbolt/internal/ln"
)

func TestMintVerifyAndMockHODLFlow(t *testing.T) {
	ctx := context.Background()
	mockLN := ln.NewMock()
	secret := []byte("super-secret-pod-hmac-key")
	now := time.Now()

	inv, err := mockLN.AddHoldInvoice(ctx, 75, "job-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := Mint(secret, Claims{
		JobID:       "job-1",
		PaymentHash: inv.PaymentHash,
		AmountSats:  inv.AmountSats,
		ExpiresAt:   now.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	receipt, err := mockLN.PayHoldInvoice(ctx, inv.Invoice, 10)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := mockLN.GetInvoiceState(ctx, inv.PaymentHash)
	if state != ln.InvoiceAccepted {
		t.Fatalf("expected accepted (locked), got %s", state)
	}

	claims, err := Verify(secret, token, receipt.Preimage, now)
	if err != nil || claims.JobID != "job-1" {
		t.Fatalf("Verify failed: %+v err=%v", claims, err)
	}
	if _, err := Verify(secret, token, "0000", now); err == nil {
		t.Fatal("expected bad preimage to fail")
	}
	if _, err := Verify(secret, token, receipt.Preimage, now.Add(2*time.Minute)); err == nil {
		t.Fatal("expected expired token to fail")
	}
	if _, err := Verify([]byte("wrong-key"), token, receipt.Preimage, now); err == nil {
		t.Fatal("expected wrong secret to fail")
	}

	if err := mockLN.SettleInvoice(ctx, inv.PaymentHash); err != nil {
		t.Fatal(err)
	}
	state, _ = mockLN.GetInvoiceState(ctx, inv.PaymentHash)
	if state != ln.InvoiceSettled {
		t.Fatalf("expected settled, got %s", state)
	}
	if err := mockLN.CancelInvoice(ctx, inv.PaymentHash); err == nil {
		t.Fatal("cannot cancel an already settled invoice")
	}
}
