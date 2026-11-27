package imap

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/emersion/go-imap/v2/imapclient"
)

func metadataClient(t *testing.T, date string) (*Client, func() []string) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { b.Close() })
	var mu sync.Mutex
	var lines []string
	go func() {
		defer b.Close()
		w := bufio.NewWriter(b)
		fmt.Fprint(w, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		w.Flush()
		r := bufio.NewReader(b)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			mu.Lock()
			lines = append(lines, line)
			mu.Unlock()
			tag := strings.Fields(line)[0]
			switch {
			case strings.Contains(line, " SELECT "):
				fmt.Fprintf(w, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] valid\r\n%s OK selected\r\n", tag)
			case strings.Contains(line, " FETCH "):
				fmt.Fprintf(w, "* 1 FETCH (UID 3 RFC822.SIZE 123 %sBODY[] {5}\r\nhello)\r\n%s OK fetched\r\n", date, tag)
			default:
				fmt.Fprintf(w, "%s OK done\r\n", tag)
			}
			if w.Flush() != nil {
				return
			}
		}
	}()
	raw := imapclient.New(a, nil)
	if err := raw.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &Client{client: raw}, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), lines...) }
}
func TestFetchBodyMetadataSingleFetchAndValidity(t *testing.T) {
	c, lines := metadataClient(t, "INTERNALDATE \"12-Nov-2026 08:00:00 +0000\" ")
	if _, err := c.FetchBodyMetadataWithValidity(t.Context(), "INBOX", 3, 8); err == nil {
		t.Fatal("accepted stale validity")
	}
	for _, line := range lines() {
		if strings.Contains(line, " FETCH ") {
			t.Fatal("fetched stale UID")
		}
	}
	m, err := c.FetchBodyMetadataWithValidity(t.Context(), "INBOX", 3, 7)
	if err != nil || string(m.Raw) != "hello" || m.Size != 123 || !m.InternalDate.Equal(time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("metadata=%+v err=%v", m, err)
	}
	n := 0
	for _, line := range lines() {
		if strings.Contains(line, " FETCH ") {
			n++
			for _, v := range []string{"INTERNALDATE", "RFC822.SIZE", "BODY.PEEK[]"} {
				if !strings.Contains(line, v) {
					t.Errorf("missing %s: %s", v, line)
				}
			}
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}
func TestFetchBodyMetadataMissingDateAndOversize(t *testing.T) {
	c, _ := metadataClient(t, "")
	if _, err := c.FetchBodyMetadataWithValidity(t.Context(), "INBOX", 3, 7); err == nil {
		t.Fatal("accepted absent INTERNALDATE")
	}
	c, _ = metadataClient(t, "INTERNALDATE \"12-Nov-2026 08:00:00 +0000\" ")
	_, err := c.FetchBodyMetadataWithValidity(message.WithDownloadLimit(context.Background(), 2), "INBOX", 3, 7)
	var large *message.TooLargeError
	if !errors.As(err, &large) || large.Size != 5 || large.Limit != 2 || !c.closed {
		t.Fatalf("oversize=%v closed=%v", err, c.closed)
	}
}
