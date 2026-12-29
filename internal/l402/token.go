package l402

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Claims binds a capability token to a specific job and Lightning payment hash.
type Claims struct {
	JobID       string `json:"job_id"`
	PaymentHash string `json:"payment_hash"`
	AmountSats  int64  `json:"amount_sats"`
	ExpiresAt   int64  `json:"expires_at"`
}

// Mint signs an L402 token (base64url(payload).base64url(hmac)) using secret.
func Mint(secret []byte, c Claims) (string, error) {
	if len(secret) == 0 {
		return "", errors.New("empty L402 signing secret")
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	encPayload := base64.RawURLEncoding.EncodeToString(payload)
	mac := sign(secret, encPayload)
	return encPayload + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

// Verify checks token signature, expiration, and that SHA-256(preimage) matches Claims.PaymentHash.
func Verify(secret []byte, token, preimageHex string, now time.Time) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return Claims{}, errors.New("malformed L402 token")
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, errors.New("invalid token signature encoding")
	}
	wantSig := sign(secret, parts[0])
	if !hmac.Equal(gotSig, wantSig) {
		return Claims{}, errors.New("invalid L402 token signature")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Claims{}, errors.New("invalid token payload encoding")
	}
	var c Claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return Claims{}, err
	}
	if now.Unix() > c.ExpiresAt {
		return Claims{}, errors.New("L402 token expired")
	}
	preBytes, err := hex.DecodeString(preimageHex)
	if err != nil || len(preBytes) != 32 {
		return Claims{}, errors.New("invalid payment preimage")
	}
	sum := sha256.Sum256(preBytes)
	if hex.EncodeToString(sum[:]) != c.PaymentHash {
		return Claims{}, errors.New("preimage does not match payment hash")
	}
	return c, nil
}

// FormatHeader formats the standard Authorization: L402 <macaroon>:<preimage> header.
func FormatHeader(token, preimage string) string {
	return "L402 " + token + ":" + preimage
}

// ParseHeader extracts macaroon and preimage from an Authorization header.
func ParseHeader(header string) (token, preimage string, ok bool) {
	if !strings.HasPrefix(header, "L402 ") {
		return "", "", false
	}
	body := strings.TrimPrefix(header, "L402 ")
	token, preimage, ok = strings.Cut(body, ":")
	if !ok || token == "" || preimage == "" {
		return "", "", false
	}
	return token, preimage, true
}

func ChallengeHeader(token, invoice string) string {
	return fmt.Sprintf(`L402 macaroon="%s", invoice="%s"`, token, invoice)
}

func sign(secret []byte, data string) []byte {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(data))
	return h.Sum(nil)
}
