package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"golang.org/x/crypto/argon2"
)

const (
	saltSize   = 16
	keySize    = 32
	argonTime  = 1
	argonMem   = 64 * 1024
	argonTurns = 4
)

// Identity holds a local secp256k1 keypair. The private key is never exported or formatted.
type Identity struct {
	privBytes []byte
	pubKeyHex string
}

type encryptedFile struct {
	PubKeyHex  string `json:"pubkey_hex"`
	SaltHex    string `json:"salt_hex"`
	NonceHex   string `json:"nonce_hex"`
	CipherHex  string `json:"cipher_hex"`
	CipherName string `json:"cipher"`
}

func Generate() (*Identity, error) {
	priv, err := btcec.NewPrivateKey()
	if err != nil {
		return nil, err
	}
	return fromPrivBytes(priv.Serialize())
}

func fromPrivBytes(b []byte) (*Identity, error) {
	if len(b) != 32 {
		return nil, errors.New("invalid private key length")
	}
	_, pub := btcec.PrivKeyFromBytes(b)
	cp := make([]byte, 32)
	copy(cp, b)
	return &Identity{
		privBytes: cp,
		pubKeyHex: hex.EncodeToString(schnorr.SerializePubKey(pub)),
	}, nil
}

// PubKeyHex returns the 32-byte x-only Nostr public key in hex.
func (id *Identity) PubKeyHex() string { return id.pubKeyHex }

// String intentionally omits the private key so logging an Identity cannot leak secrets.
func (id *Identity) String() string { return fmt.Sprintf("Identity{pubkey:%s}", id.pubKeyHex) }

// Zero wipes the in-memory private key bytes.
func (id *Identity) Zero() {
	for i := range id.privBytes {
		id.privBytes[i] = 0
	}
}

// SignBIP340 signs a 32-byte digest with the private key without exposing it.
func (id *Identity) SignBIP340(hash32 []byte) (string, error) {
	priv, _ := btcec.PrivKeyFromBytes(id.privBytes)
	sig, err := schnorr.Sign(priv, hash32)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sig.Serialize()), nil
}

// SharedSecretX computes the 32-byte secp256k1 ECDH x-coordinate with a peer's x-only Nostr pubkey (NIP-44).
func (id *Identity) SharedSecretX(peerPubKeyHex string) ([]byte, error) {
	xOnly, err := hex.DecodeString(peerPubKeyHex)
	if err != nil || len(xOnly) != 32 {
		return nil, errors.New("invalid peer pubkey hex")
	}
	// BIP-340 x-only pubkeys lift to the even-Y compressed point (0x02 || x).
	peerPub, err := secp256k1.ParsePubKey(append([]byte{0x02}, xOnly...))
	if err != nil {
		return nil, err
	}
	priv, _ := btcec.PrivKeyFromBytes(id.privBytes)
	return btcec.GenerateSharedSecret(priv, peerPub), nil
}

func deriveKey(passphrase string, salt []byte) []byte {
	return argon2.IDKey([]byte(passphrase), salt, argonTime, argonMem, argonTurns, keySize)
}

func (id *Identity) SaveEncrypted(path, passphrase string) error {
	if passphrase == "" {
		return errors.New("passphrase must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	key := deriveKey(passphrase, salt)
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()

	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	ciphertext := gcm.Seal(nil, nonce, id.privBytes, []byte(id.pubKeyHex))

	ef := encryptedFile{
		PubKeyHex:  id.pubKeyHex,
		SaltHex:    hex.EncodeToString(salt),
		NonceHex:   hex.EncodeToString(nonce),
		CipherHex:  hex.EncodeToString(ciphertext),
		CipherName: "argon2id-aes256gcm",
	}
	data, err := json.MarshalIndent(ef, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func LoadEncrypted(path, passphrase string) (*Identity, error) {
	if passphrase == "" {
		return nil, errors.New("passphrase must not be empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ef encryptedFile
	if err := json.Unmarshal(raw, &ef); err != nil {
		return nil, err
	}
	salt, err := hex.DecodeString(ef.SaltHex)
	if err != nil {
		return nil, err
	}
	nonce, err := hex.DecodeString(ef.NonceHex)
	if err != nil {
		return nil, err
	}
	ciphertext, err := hex.DecodeString(ef.CipherHex)
	if err != nil {
		return nil, err
	}
	key := deriveKey(passphrase, salt)
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, ciphertext, []byte(ef.PubKeyHex))
	if err != nil {
		return nil, errors.New("decryption failed: wrong passphrase or corrupted keystore")
	}
	defer func() {
		for i := range plain {
			plain[i] = 0
		}
	}()

	id, err := fromPrivBytes(plain)
	if err != nil {
		return nil, err
	}
	if id.pubKeyHex != ef.PubKeyHex {
		id.Zero()
		return nil, errors.New("keystore integrity check failed: pubkey mismatch")
	}
	return id, nil
}
