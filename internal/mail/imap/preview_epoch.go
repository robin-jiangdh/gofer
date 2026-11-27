package imap

import (
	"context"
	"fmt"
)

// PreviewEpoch SELECTs a folder and returns its epoch without fetching messages
// or changing flags. It is for short preview clients only. The subsequent
// FetchBodyMetadataWithValidity SELECTs again to detect an intervening rebuild.
// Existing reader and ingest paths do not call this method.
func (c *Client) PreviewEpoch(ctx context.Context, folder string) (uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if c.closed {
		return 0, fmt.Errorf("preview client is closed")
	}
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return 0, fmt.Errorf("select preview folder: %w", err)
	}
	if selected.UIDValidity == 0 {
		return 0, fmt.Errorf("preview folder UIDVALIDITY is zero")
	}
	return selected.UIDValidity, nil
}
