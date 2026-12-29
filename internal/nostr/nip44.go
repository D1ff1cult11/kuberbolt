package nostr

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/devlup-labs/kuberbolt/internal/identity"
	"golang.org/x/crypto/chacha20"
	"golang.org/x/crypto/hkdf"
)

const nip44Version = 2

func conversationKey(id *identity.Identity, peerPubKeyHex string) ([]byte, error) {
	shared, err := id.SharedSecretX(peerPubKeyHex)
	if err != nil {
		return nil, err
	}
	defer zeroBytes(shared)
	// NIP-44 v2: HKDF-extract with salt "nip44-v2"
	key := make([]byte, 32)
	r := hkdf.Extract(sha256.New, shared, []byte("nip44-v2"))
	copy(key, r)
	return key, nil
}

func messageKeys(convKey, nonce []byte) (chachaKey, chachaNonce, hmacKey []byte, err error) {
	if len(convKey) != 32 || len(nonce) != 32 {
		return nil, nil, nil, errors.New("invalid key or nonce length")
	}
	out := make([]byte, 76)
	if _, err = io.ReadFull(hkdf.Expand(sha256.New, convKey, nonce), out); err != nil {
		return nil, nil, nil, err
	}
	return out[0:32], out[32:44], out[44:76], nil
}

func calcPaddedLen(unpadded int) int {
	if unpadded <= 32 {
		return 32
	}
	nextPower := 1 << int(math.Floor(math.Log2(float64(unpadded-1)))+1)
	chunk := 32
	if nextPower > 256 {
		chunk = nextPower / 8
	}
	return chunk * ((unpadded-1)/chunk + 1)
}

func padNIP44(plain []byte) ([]byte, error) {
	n := len(plain)
	if n < 1 || n > 65535 {
		return nil, errors.New("plaintext length out of NIP-44 bounds")
	}
	buf := make([]byte, 2+calcPaddedLen(n))
	binary.BigEndian.PutUint16(buf[:2], uint16(n))
	copy(buf[2:], plain)
	return buf, nil
}

func unpadNIP44(padded []byte) ([]byte, error) {
	if len(padded) < 34 {
		return nil, errors.New("invalid padded length")
	}
	n := int(binary.BigEndian.Uint16(padded[:2]))
	if n == 0 || 2+n > len(padded) || len(padded) != 2+calcPaddedLen(n) {
		return nil, errors.New("invalid NIP-44 padding")
	}
	return padded[2 : 2+n], nil
}

func macAAD(hmacKey, nonce, ciphertext []byte) []byte {
	h := hmac.New(sha256.New, hmacKey)
	h.Write(nonce)
	h.Write(ciphertext)
	return h.Sum(nil)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// EncryptNIP44 encrypts plaintext for peerPubKeyHex using NIP-44 v2.
func EncryptNIP44(id *identity.Identity, peerPubKeyHex, plaintext string) (string, error) {
	convKey, err := conversationKey(id, peerPubKeyHex)
	if err != nil {
		return "", err
	}
	defer zeroBytes(convKey)

	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	chachaKey, chachaNonce, hmacKey, err := messageKeys(convKey, nonce)
	if err != nil {
		return "", err
	}
	defer zeroBytes(chachaKey)
	defer zeroBytes(hmacKey)

	padded, err := padNIP44([]byte(plaintext))
	if err != nil {
		return "", err
	}
	cipher, err := chacha20.NewUnauthenticatedCipher(chachaKey, chachaNonce)
	if err != nil {
		return "", err
	}
	ct := make([]byte, len(padded))
	cipher.XORKeyStream(ct, padded)

	mac := macAAD(hmacKey, nonce, ct)
	payload := make([]byte, 0, 1+len(nonce)+len(ct)+len(mac))
	payload = append(payload, nip44Version)
	payload = append(payload, nonce...)
	payload = append(payload, ct...)
	payload = append(payload, mac...)
	return base64.StdEncoding.EncodeToString(payload), nil
}

// DecryptNIP44 decrypts a NIP-44 v2 payload from peerPubKeyHex and verifies its HMAC.
func DecryptNIP44(id *identity.Identity, peerPubKeyHex, encoded string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	if len(raw) < 99 || raw[0] != nip44Version {
		return "", errors.New("unsupported or invalid NIP-44 payload")
	}
	nonce := raw[1:33]
	ct := raw[33 : len(raw)-32]
	gotMAC := raw[len(raw)-32:]

	convKey, err := conversationKey(id, peerPubKeyHex)
	if err != nil {
		return "", err
	}
	defer zeroBytes(convKey)

	chachaKey, chachaNonce, hmacKey, err := messageKeys(convKey, nonce)
	if err != nil {
		return "", err
	}
	defer zeroBytes(chachaKey)
	defer zeroBytes(hmacKey)

	wantMAC := macAAD(hmacKey, nonce, ct)
	if !hmac.Equal(gotMAC, wantMAC) {
		return "", errors.New("NIP-44 MAC verification failed")
	}
	cipher, err := chacha20.NewUnauthenticatedCipher(chachaKey, chachaNonce)
	if err != nil {
		return "", err
	}
	padded := make([]byte, len(ct))
	cipher.XORKeyStream(padded, ct)
	plain, err := unpadNIP44(padded)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
