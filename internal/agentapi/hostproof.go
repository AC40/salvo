package agentapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// HostProof is the code that ties a host key to the machine config of a
// server. proof is Machine.HostProof and hostKey is "<type> <base64>".
func HostProof(proof, hostKey string) string {
	h := hmac.New(sha256.New, []byte(proof))
	h.Write([]byte("salvo host key\x00" + hostKey))
	return hex.EncodeToString(h.Sum(nil))
}
