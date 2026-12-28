package wallapop

import (
	"crypto/rand"
	"crypto/sha256"
	"fmt"
)

func randomUUID() string {
	var b [16]byte
	rand.Read(b[:])
	return formatUUID(b)
}

// uuidFrom always answers the same id for the same seed.
func uuidFrom(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return formatUUID([16]byte(sum[:16]))
}

func formatUUID(b [16]byte) string {
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
