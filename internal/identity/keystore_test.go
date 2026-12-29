package identity

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeystoreRoundTripAndSecurity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "identity.enc")

	id, err := Generate()
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	defer id.Zero()

	if len(id.PubKeyHex()) != 64 {
		t.Fatalf("expected 64-char x-only pubkey hex, got %d", len(id.PubKeyHex()))
	}
	privHex := hex.EncodeToString(id.privBytes)
	if strings.Contains(id.String(), privHex) {
		t.Fatal("Identity.String() leaked private key")
	}

	if err := id.SaveEncrypted(path, ""); err == nil {
		t.Fatal("expected error for empty passphrase")
	}
	if err := id.SaveEncrypted(path, "correct horse battery staple"); err != nil {
		t.Fatalf("SaveEncrypted failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}

	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), privHex) {
		t.Fatal("keystore file contains plaintext private key")
	}

	if _, err := LoadEncrypted(path, "wrong-passphrase"); err == nil {
		t.Fatal("expected error for wrong passphrase")
	}

	loaded, err := LoadEncrypted(path, "correct horse battery staple")
	if err != nil {
		t.Fatalf("LoadEncrypted failed: %v", err)
	}
	defer loaded.Zero()

	if loaded.PubKeyHex() != id.PubKeyHex() {
		t.Fatalf("pubkey mismatch: want %s, got %s", id.PubKeyHex(), loaded.PubKeyHex())
	}
}
