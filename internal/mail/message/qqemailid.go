package message

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// QQEmailID returns the trimmed X-QQ-Mid when present. Otherwise it returns
// the first 32 hex characters of SHA-256 over Message-ID|UIDVALIDITY|UID.
// The fallback changes after a mailbox rebuild changes UIDVALIDITY, so old
// lookups miss; the X-QQ-Mid branch is stable for QQ/Exmail mailboxes.
func QQEmailID(qqMid, messageID string, uidValidity, uid uint32) string {
	if qqMid = strings.TrimSpace(qqMid); qqMid != "" {
		return qqMid
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", messageID, uidValidity, uid)))
	return fmt.Sprintf("%x", sum[:])[:32]
}
