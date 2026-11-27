package imap

import (
	"context"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"io"
	"time"
)

// BodyMetadata contains the server receipt date and size from the same PEEK as Raw.
type BodyMetadata struct {
	Raw          []byte
	InternalDate time.Time
	Size         int64
}

// FetchBodyMetadataWithValidity refuses stale epochs and missing INTERNALDATE.
// Oversize literals close the connection using the reader's download limit.
func (c *Client) FetchBodyMetadataWithValidity(ctx context.Context, folderRemoteName string, uid uint32, expectedValidity uint32) (BodyMetadata, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return BodyMetadata{}, err
	}
	if c.closed {
		return BodyMetadata{}, fmt.Errorf("client is closed")
	}

	selected, err := c.client.Select(folderRemoteName, nil).Wait()
	if err != nil {
		return BodyMetadata{}, fmt.Errorf("select %s: %w", folderRemoteName, err)
	}
	defer c.unselect()
	if expectedValidity != 0 && selected.UIDValidity != expectedValidity {
		return BodyMetadata{}, fmt.Errorf("IMAP UIDVALIDITY changed during body fetch")
	}

	var uidSet imap.UIDSet
	uidSet.AddNum(imap.UID(uid))

	fetchOpts := &imap.FetchOptions{
		InternalDate: true,
		RFC822Size:   true,
		BodySection: []*imap.FetchItemBodySection{
			{Peek: true},
		},
	}

	cmd := c.client.Fetch(uidSet, fetchOpts)
	limit := message.DownloadLimit(ctx, message.MaxDownloadBytes)

	var metadata BodyMetadata

	for {
		msg := cmd.Next()
		if msg == nil {
			break
		}

		for {
			item := msg.Next()
			if item == nil {
				break
			}

			switch item := item.(type) {
			case imapclient.FetchItemDataInternalDate:
				metadata.InternalDate = item.Time
			case imapclient.FetchItemDataRFC822Size:
				metadata.Size = item.Size
			}
			section, ok := item.(imapclient.FetchItemDataBodySection)
			if !ok {
				continue
			}

			// The server announces the size before sending the message, so a
			// message over the limit is refused without reading it. The rest
			// of it is still on its way, so the connection is closed. Closing
			// waits for the message to be consumed, which fails at once when
			// the connection is gone.
			if size := section.Literal.Size(); size > limit {
				c.closed = true
				if c.stopContext != nil {
					c.stopContext()
				}
				closed := make(chan struct{})
				go func() {
					_ = c.client.Close()
					close(closed)
				}()
				_, _ = io.Copy(io.Discard, section.Literal)
				<-closed
				return BodyMetadata{}, &message.TooLargeError{Size: size, Limit: limit}
			}
			body, err := io.ReadAll(section.Literal)
			if err != nil {
				return BodyMetadata{}, fmt.Errorf("read body literal: %w", err)
			}
			metadata.Raw = body
		}
	}

	if err := cmd.Close(); err != nil {
		return BodyMetadata{}, fmt.Errorf("fetch body: %w", err)
	}

	if len(metadata.Raw) == 0 {
		return BodyMetadata{}, fmt.Errorf("no body data returned for UID %d", uid)
	}

	if metadata.InternalDate.IsZero() {
		return BodyMetadata{}, fmt.Errorf("no INTERNALDATE returned for UID %d", uid)
	}
	return metadata, nil
}
