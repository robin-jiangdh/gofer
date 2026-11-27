package ingestredis

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestHeartbeatRESPAndNonFatalFailures(t *testing.T) {
	h := New(true, "unused", "alex", 0)
	h.now = func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.FixedZone("invented", 3600)) }
	calls := 0
	h.dial = func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		calls++
		go func() {
			defer b.Close()
			want := "*5\r\n$3\r\nSET\r\n$26\r\nmail_ingest_heartbeat:alex\r\n$20\r\n2026-11-28T11:00:00Z\r\n$2\r\nEX\r\n$2\r\n90\r\n"
			raw := make([]byte, len(want))
			if _, err := io.ReadFull(b, raw); err != nil || string(raw) != want {
				t.Errorf("transcript=%q err=%v", raw, err)
			}
			io.WriteString(b, "+OK\r\n")
		}()
		return a, nil
	}
	if err := h.Beat(t.Context()); err != nil || h.LastError() != nil {
		t.Fatal(err, h.LastError())
	}
	if err := h.Beat(t.Context()); err != nil || calls != 2 {
		t.Fatal(err, calls)
	}
	h.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("invented") }
	if err := h.Beat(t.Context()); err != nil || h.LastError() == nil {
		t.Fatal(err, h.LastError())
	}
	h.enabled = false
	h.dial = func(context.Context, string, string) (net.Conn, error) { t.Fatal("disabled dial"); return nil, nil }
	if h.Beat(t.Context()) != nil {
		t.Fatal("disabled error")
	}
}
func TestRESPEncodingAndRejectedReplies(t *testing.T) {
	if got := encode("a\r\nb", ""); got != "*2\r\n$4\r\na\r\nb\r\n$0\r\n\r\n" {
		t.Fatal(got)
	}
	for _, line := range []string{"-ERR failed\r\n", "+PONG\r\n", "+OK\n", "", strings.Repeat("x", 5000)} {
		if readOK(bufio.NewReader(strings.NewReader(line))) == nil {
			t.Fatal("accepted reply", line)
		}
	}
}
func TestHeartbeatCancellationInterruptsPipe(t *testing.T) {
	h := New(true, "unused", "alex", time.Second)
	h.dial = func(context.Context, string, string) (net.Conn, error) {
		a, b := net.Pipe()
		t.Cleanup(func() { b.Close() })
		return a, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	start := time.Now()
	if h.Beat(ctx) != nil || h.LastError() == nil || time.Since(start) > time.Second {
		t.Fatal(h.LastError())
	}
}
