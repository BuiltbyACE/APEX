// Package deviceauth signs and verifies edge-to-central sync requests with a
// per-device HMAC-SHA256 secret. The signed payload binds the timestamp, device
// identity and exact request body bytes so a shared bearer token alone cannot
// impersonate another edge device or tamper with a batch.
package deviceauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"
)

const (
	HeaderDeviceID  = "X-Edge-Device-ID"
	HeaderTimestamp = "X-Edge-Timestamp"
	HeaderSignature = "X-Edge-Signature"
)

// Sign returns hex(HMAC-SHA256(secret, timestamp + "\n" + deviceID + "\n" + hex(sha256(body)))).
func Sign(secret, deviceID, timestamp string, body []byte) string {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("\n"))
	mac.Write([]byte(deviceID))
	mac.Write([]byte("\n"))
	mac.Write([]byte(hex.EncodeToString(sum[:])))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify compares the expected and presented signatures in constant time using
// hmac.Equal over decoded fixed-size MAC bytes (or a fixed dummy MAC on bad hex).
func Verify(secret, deviceID, timestamp, sig string, body []byte) bool {
	sum := sha256.Sum256(body)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("\n"))
	mac.Write([]byte(deviceID))
	mac.Write([]byte("\n"))
	mac.Write([]byte(hex.EncodeToString(sum[:])))
	expected := mac.Sum(nil)

	got, err := hex.DecodeString(sig)
	if err != nil || len(got) != len(expected) {
		hmac.Equal(make([]byte, len(expected)), expected)
		return false
	}
	return hmac.Equal(got, expected)
}

// ApplyHeaders sets the device identity, RFC3339 timestamp and signature headers.
func ApplyHeaders(h http.Header, secret, deviceID string, now time.Time, body []byte) {
	ts := now.UTC().Format(time.RFC3339Nano)
	h.Set(HeaderDeviceID, deviceID)
	h.Set(HeaderTimestamp, ts)
	h.Set(HeaderSignature, Sign(secret, deviceID, ts, body))
}
