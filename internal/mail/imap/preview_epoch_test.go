package imap

import (
	"bufio"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/emersion/go-imap/v2/imapclient"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPreviewEpochAndMetadataCommandsAreReadOnly(t *testing.T) {
	c, commands := metadataClient(t, `INTERNALDATE "12-Nov-2026 08:00:00 +0000" `)
	validity, err := c.PreviewEpoch(t.Context(), "INBOX")
	if err != nil || validity != 7 {
		t.Fatalf("epoch=%d err=%v", validity, err)
	}
	before := commands()
	for _, line := range before {
		if strings.Contains(line, "FETCH") {
			t.Fatal("epoch lookup fetched mail")
		}
	}
	if _, err := c.FetchBodyMetadataWithValidity(t.Context(), "INBOX", 3, validity); err != nil {
		t.Fatal(err)
	}
	fetches := 0
	for _, line := range commands() {
		upper := strings.ToUpper(line)
		for _, denied := range []string{" STORE ", " EXPUNGE", " APPEND ", " COPY ", " MOVE "} {
			if strings.Contains(upper, denied) {
				t.Fatalf("write command: %s", line)
			}
		}
		if strings.Contains(upper, " FETCH ") {
			fetches++
			if !strings.Contains(upper, "BODY.PEEK[]") {
				t.Fatalf("non-PEEK fetch: %s", line)
			}
		}
	}
	if fetches != 1 {
		t.Fatalf("FETCH count=%d", fetches)
	}
}

// The fake server announces a huge literal and never sends even one body byte.
// The operation can finish only if size refusal closes the connection first.
func TestPreviewMetadataRefusesAnnouncedLiteralWithoutPayload(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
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
			tag := strings.Fields(line)[0]
			if strings.Contains(line, " SELECT ") {
				fmt.Fprintf(w, "* 1 EXISTS\r\n* OK [UIDVALIDITY 7] valid\r\n%s OK selected\r\n", tag)
				w.Flush()
			} else if strings.Contains(line, " FETCH ") {
				fmt.Fprint(w, "* 1 FETCH (UID 3 RFC822.SIZE 67108865 INTERNALDATE \"12-Nov-2026 08:00:00 +0000\" BODY[] {67108865}\r\n")
				w.Flush()
				var one [1]byte
				_, _ = b.Read(one[:])
				return
			} else {
				fmt.Fprintf(w, "%s OK done\r\n", tag)
				w.Flush()
			}
		}
	}()
	raw := imapclient.New(a, nil)
	if err := raw.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	c := &Client{client: raw}
	defer c.Close()
	done := make(chan error, 1)
	go func() { _, err := c.FetchBodyMetadataWithValidity(t.Context(), "INBOX", 3, 7); done <- err }()
	select {
	case err := <-done:
		var large *message.TooLargeError
		if !errors.As(err, &large) || large.CanDownloadFully() {
			t.Fatalf("literal refusal: %v", err)
		}
	case <-time.After(5 * time.Second):
		a.Close()
		t.Fatal("fetch tried to read an oversized literal")
	}
}
