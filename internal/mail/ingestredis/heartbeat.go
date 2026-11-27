// Package ingestredis implements the optional, non-fatal Redis heartbeat.
package ingestredis

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Heartbeat binds a mailbox at construction, satisfying ingest.Heartbeat.
// Each enabled Beat opens and closes its own connection, bounded to five seconds.
// Errors are available through LastError but never stop the ingest driver.
type Heartbeat struct {
	enabled          bool
	address, mailbox string
	timeout          time.Duration
	dial             func(context.Context, string, string) (net.Conn, error)
	now              func() time.Time
	mu               sync.Mutex
	lastErr          error
}

// New constructs a heartbeat without connecting. Nonpositive timeout uses five seconds.
func New(enabled bool, address, mailbox string, timeout time.Duration) *Heartbeat {
	if timeout <= 0 || timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	return &Heartbeat{enabled: enabled, address: address, mailbox: mailbox, timeout: timeout, dial: (&net.Dialer{}).DialContext, now: time.Now}
}

// Beat sends SET mail_ingest_heartbeat:<mailbox> <UTC-RFC3339> EX 90.
// Disabled heartbeats do no I/O; enabled failures are deliberately non-fatal.
func (h *Heartbeat) Beat(ctx context.Context) error {
	if !h.enabled {
		return nil
	}
	err := h.beat(ctx)
	h.mu.Lock()
	h.lastErr = err
	h.mu.Unlock()
	return nil
}
func (h *Heartbeat) beat(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	conn, err := h.dial(ctx, "tcp", h.address)
	if err != nil {
		return fmt.Errorf("dial heartbeat: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set heartbeat deadline: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if _, err := io.WriteString(conn, encode("SET", "mail_ingest_heartbeat:"+h.mailbox, h.now().UTC().Format(time.RFC3339), "EX", "90")); err != nil {
		return fmt.Errorf("write heartbeat: %w", err)
	}
	return readOK(bufio.NewReader(conn))
}

// LastError returns the most recent enabled heartbeat failure for diagnostics.
func (h *Heartbeat) LastError() error { h.mu.Lock(); defer h.mu.Unlock(); return h.lastErr }
func encode(args ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, arg := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(arg), arg)
	}
	return b.String()
}
func readOK(r *bufio.Reader) error {
	// Bound even malformed replies; Redis SET has exactly one short status line.
	b, err := r.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read heartbeat reply: %w", err)
	}
	if string(b) != "+OK\r\n" {
		return fmt.Errorf("Redis refused heartbeat")
	}
	return nil
}
