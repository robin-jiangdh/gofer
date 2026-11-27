package imap

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2/imapclient"
)

func headerRangeClient(t *testing.T, epoch, next uint32) (*Client, func() string) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = serverConn.Close() })
	var commands strings.Builder
	go func() {
		defer serverConn.Close()
		r := bufio.NewReader(serverConn)
		w := bufio.NewWriter(serverConn)
		fmt.Fprint(w, "* PREAUTH [CAPABILITY IMAP4rev1] ready\r\n")
		_ = w.Flush()
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			commands.WriteString(line)
			tag := strings.Fields(line)[0]
			if strings.Contains(line, " SELECT ") {
				fmt.Fprintf(w, "* 2 EXISTS\r\n* OK [UIDVALIDITY %d] valid\r\n* OK [UIDNEXT %d] next\r\n%s OK selected\r\n", epoch, next, tag)
			} else if strings.Contains(line, " UID FETCH ") {
				raw := "Date: Fri, 2 Oct 2026 12:30:00 +0000\r\nSubject: Invented lunch\r\nFrom: Alex <alex@example.test>\r\nTo: Sam <sam@example.test>\r\nMessage-ID: <lunch@example.test>\r\nX-QQ-Mid: qq-lunch\r\n\r\n"
				fmt.Fprintf(w, "* 1 FETCH (UID 5 INTERNALDATE \"12-Nov-2026 08:00:00 +0000\" RFC822.SIZE 321 BODY[HEADER.FIELDS (DATE SUBJECT FROM TO MESSAGE-ID X-QQ-MID)] {%d}\r\n%s)\r\n%s OK fetched\r\n", len(raw), raw, tag)
			} else {
				fmt.Fprintf(w, "%s OK done\r\n", tag)
			}
			if w.Flush() != nil {
				return
			}
		}
	}()
	raw := imapclient.New(clientConn, nil)
	if err := raw.WaitGreeting(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return &Client{client: raw}, func() string { return commands.String() }
}

func TestFetchHeaderRangePEEKOnlyExtractionAndEpoch(t *testing.T) {
	c, commands := headerRangeClient(t, 7, 6)
	rows, epoch, next, err := c.FetchHeaderRange(context.Background(), "INBOX", 0, 2, 7)
	if err != nil || epoch != 7 || next != 6 || len(rows) != 1 || rows[0].UID != 5 || rows[0].Size != 321 || !rows[0].InternalDate.Equal(time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)) {
		t.Fatalf("rows=%+v epoch=%d next=%d err=%v", rows, epoch, next, err)
	}
	if rows[0].Headers.QQMid != "qq-lunch" || rows[0].Headers.MessageID != "lunch@example.test" || rows[0].Headers.Subject != "Invented lunch" || rows[0].DateHeader != "Fri, 2 Oct 2026 12:30:00 +0000" {
		t.Fatalf("headers=%+v raw date=%q", rows[0].Headers, rows[0].DateHeader)
	}
	cmds := strings.ToUpper(commands())
	if !strings.Contains(cmds, "BODY.PEEK[HEADER.FIELDS") || strings.Contains(cmds, " STORE ") || strings.Contains(cmds, " EXPUNGE") || strings.Contains(cmds, " APPEND ") || strings.Contains(cmds, " COPY ") || strings.Contains(cmds, " MOVE ") {
		t.Fatalf("unsafe protocol commands: %s", commands())
	}
	if _, _, _, err := c.FetchHeaderRange(context.Background(), "INBOX", 1, 2, 8); err != ErrHeaderValidityChanged {
		t.Fatalf("epoch refusal=%v", err)
	}
	cmds = strings.ToUpper(commands())
	if strings.Count(cmds, " UID FETCH ") != 1 {
		t.Fatalf("stale epoch fetched: %s", commands())
	}
}

func TestFetchHeaderRangeEmptyAndAboveUIDNext(t *testing.T) {
	c, commands := headerRangeClient(t, 7, 1)
	rows, epoch, _, err := c.FetchHeaderRange(context.Background(), "INBOX", 0, 50, 0)
	if err != nil || len(rows) != 0 || epoch != 7 || strings.Contains(strings.ToUpper(commands()), " UID FETCH ") {
		t.Fatalf("empty rows=%v epoch=%d err=%v commands=%s", rows, epoch, err, commands())
	}
	c, commands = headerRangeClient(t, 7, 6)
	rows, _, _, err = c.FetchHeaderRange(context.Background(), "INBOX", 10, 20, 0)
	if err != nil || len(rows) != 0 || strings.Contains(strings.ToUpper(commands()), " UID FETCH ") {
		t.Fatalf("above UIDNext rows=%v err=%v commands=%s", rows, err, commands())
	}
}
