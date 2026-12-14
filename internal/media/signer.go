package media

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"time"
)

// MediaSigner signs and verifies short-lived media URLs using HMAC-SHA256.
type MediaSigner struct {
	key []byte
	ttl int
	now func() time.Time
}

// NewMediaSigner creates a MediaSigner from a 64-char hex key (32 bytes) and TTL in seconds.
func NewMediaSigner(keyHex string, ttlSeconds int) (*MediaSigner, error) {
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != 32 {
		return nil, errors.New("supply a 32-byte hex signing key")
	}
	if ttlSeconds < 1 || ttlSeconds > 600 {
		return nil, errors.New("media_url_ttl_seconds must be between 1 and 600")
	}
	return &MediaSigner{
		key: key,
		ttl: ttlSeconds,
		now: time.Now,
	}, nil
}

// Signature computes the hex HMAC-SHA256 matching Python's feiyu-media-v1 claim format.
func (s *MediaSigner) Signature(character, owner, item, delivery string, expires int64) string {
	claims := []any{"feiyu-media-v1", character, owner, item, delivery, expires}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(claims)
	// Strip trailing newline added by json.Encoder.
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	mac := hmac.New(sha256.New, s.key)
	_, _ = mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

// URL constructs a signed media path + query string.
func (s *MediaSigner) URL(character, owner, item, delivery string) string {
	expires := s.now().Unix() + int64(s.ttl)
	sig := s.Signature(character, owner, item, delivery, expires)
	prefix := fmt.Sprintf("/v1/characters/%s/owners/%s/media/", character, owner)
	params := url.Values{}
	params.Set("delivery_id", delivery)
	params.Set("expires", strconv.FormatInt(expires, 10))
	params.Set("sig", sig)
	return prefix + url.PathEscape(item) + "?" + params.Encode()
}

// Valid checks expiration bounds and constant-time HMAC equality.
func (s *MediaSigner) Valid(character, owner, item, delivery string, expires int64, signature string) bool {
	now := s.now().Unix()
	if expires <= now || expires > now+int64(s.ttl) || !isASCII(signature) {
		return false
	}
	expected := s.Signature(character, owner, item, delivery, expires)
	return hmac.Equal([]byte(signature), []byte(expected))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}
