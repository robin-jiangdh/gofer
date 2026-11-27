package imap

import (
	"net"
	"testing"

	"github.com/emersion/go-imap/v2/imapclient"
)

// NewIngestTestClient exposes the Stage 2 pipe server to external integration
// tests, avoiding an ingest-to-imap test import cycle. No socket is opened.
func NewIngestTestClient(t *testing.T, observe func(string), headers ...string) *Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = serverConn.Close() })
	go serveUnescapedEnvelope(serverConn, 7, headers, observe)
	raw := imapclient.New(clientConn, nil)
	if err := raw.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return &Client{accountID: "acc", client: raw}
}
