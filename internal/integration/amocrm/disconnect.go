package amocrm

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// ValidDisconnectSignature verifies the signature of an amoCRM OAuth disconnect hook.
func ValidDisconnectSignature(client, account, signature string, secret []byte) bool {
	if len(signature) != sha256.Size*2 {
		return false
	}
	got, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(client + "|" + account))
	return hmac.Equal(got, mac.Sum(nil))
}
