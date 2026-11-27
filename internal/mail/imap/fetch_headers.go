package imap

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// HeaderRow contains only list metadata returned by a header PEEK fetch.
type HeaderRow struct {
	UID          uint32
	InternalDate time.Time
	Size         int64
	Headers      message.SyncHeaders
	DateHeader   string
}

// ErrHeaderValidityChanged refuses a header fetch after a mailbox rebuild.
var ErrHeaderValidityChanged = errors.New("IMAP UIDVALIDITY changed during header fetch")

// FetchHeaderRange SELECTs once, validates an optional epoch, then fetches only
// the sync header fields with PEEK. It does not read or update reader state.
// Bounds are inclusive. lo=0 means the last hi UIDs below SELECT's UIDNext,
// allowing a first page to use exactly one SELECT and one FETCH. hi=0 is empty.
func (c *Client) FetchHeaderRange(ctx context.Context, folder string, lo, hi, expectedValidity uint32) ([]HeaderRow, uint32, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, 0, 0, err
	}
	if c.closed {
		return nil, 0, 0, fmt.Errorf("client is closed")
	}
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("select %s: %w", folder, err)
	}
	defer c.unselect()
	epoch, next := selected.UIDValidity, uint32(selected.UIDNext)
	if expectedValidity != 0 && epoch != expectedValidity {
		return nil, epoch, next, ErrHeaderValidityChanged
	}
	if epoch == 0 {
		return nil, 0, next, fmt.Errorf("IMAP UIDVALIDITY is zero")
	}
	if next == 0 {
		return nil, epoch, next, fmt.Errorf("IMAP UIDNext is zero")
	}
	if next <= 1 || hi == 0 || (lo != 0 && hi < lo) {
		return []HeaderRow{}, epoch, next, nil
	}
	if lo == 0 {
		count := hi
		hi = next - 1
		lo = 1
		if hi >= count {
			lo = hi - count + 1
		}
	}
	if lo >= next {
		return []HeaderRow{}, epoch, next, nil
	}
	if hi >= next {
		hi = next - 1
	}
	var set imap.UIDSet
	set.AddRange(imap.UID(lo), imap.UID(hi))
	opts := syncFetchOptions()
	opts.Flags = false
	cmd := c.client.Fetch(set, opts)
	rows := make([]HeaderRow, 0)
	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}
		row := HeaderRow{}
		hasDate, hasSize := false, false
		for {
			item := msg.Next()
			if item == nil {
				break
			}
			switch v := item.(type) {
			case imapclient.FetchItemDataUID:
				row.UID = uint32(v.UID)
			case imapclient.FetchItemDataInternalDate:
				row.InternalDate = v.Time
				hasDate = !v.Time.IsZero()
			case imapclient.FetchItemDataRFC822Size:
				row.Size = v.Size
				hasSize = true
			case imapclient.FetchItemDataBodySection:
				raw, readErr := io.ReadAll(v.Literal)
				if readErr != nil {
					return nil, epoch, next, fmt.Errorf("read header literal: %w", readErr)
				}
				row.Headers = message.ParseSyncHeaders(raw)
				fields, _ := textproto.NewReader(bufio.NewReader(bytes.NewReader(raw))).ReadMIMEHeader()
				row.DateHeader = fields.Get("Date")
			}
		}
		if row.UID != 0 {
			if !hasDate || !hasSize {
				return nil, epoch, next, fmt.Errorf("FETCH UID %d omitted INTERNALDATE or RFC822.SIZE", row.UID)
			}
			rows = append(rows, row)
		}
	}
	if err := cmd.Close(); err != nil {
		return nil, epoch, next, fmt.Errorf("fetch headers: %w", err)
	}
	return rows, epoch, next, nil
}
