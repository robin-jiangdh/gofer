package message

import "testing"

func TestQQEmailID(t *testing.T) {
	for _, tc := range []struct {
		name, qqMid, messageID string
		uidValidity, uid       uint32
		want                   string
	}{
		{"pinned message id", "", "<abc@example.com>", 1666149986, 12345, "59cf56ae7e2de174b20e4b01241eed97"},
		{"pinned empty message id", "", "", 1666149986, 12345, "a959ee2988acde2be7467d47bc582913"},
		{"trimmed QQ id", "  qq-mid-123  ", "ignored@example.com", 8, 19, "qq-mid-123"},
		{"whitespace QQ id falls back", " \t\r\n ", "<made-up@example.com>", 41, 73, "17ee3c029433ad3ce37da2ba43358329"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := QQEmailID(tc.qqMid, tc.messageID, tc.uidValidity, tc.uid)
			if got != tc.want {
				t.Fatalf("QQEmailID() = %q, want %q", got, tc.want)
			}
		})
	}
}
