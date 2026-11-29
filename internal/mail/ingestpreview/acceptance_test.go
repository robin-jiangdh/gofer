package ingestpreview

import (
	"context"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestlist"
)

type acceptanceListClient struct {
	commands []string
}

func (c *acceptanceListClient) FetchHeaderRange(context.Context, string, uint32, uint32, uint32) ([]imap.HeaderRow, uint32, uint32, error) {
	c.commands = append(c.commands, "headers")
	return []imap.HeaderRow{{UID: 5}}, 7, 6, nil
}
func (c *acceptanceListClient) Close() error {
	c.commands = append(c.commands, "close")
	return nil
}
func (c *acceptanceListClient) Store()   { c.commands = append(c.commands, "STORE") }
func (c *acceptanceListClient) Expunge() { c.commands = append(c.commands, "EXPUNGE") }
func (c *acceptanceListClient) Append()  { c.commands = append(c.commands, "APPEND") }
func (c *acceptanceListClient) Copy()    { c.commands = append(c.commands, "COPY") }
func (c *acceptanceListClient) Move()    { c.commands = append(c.commands, "MOVE") }

func TestStage6ListEndpointClosesClientAndDoesNotMutateMailbox(t *testing.T) {
	c := &acceptanceListClient{}
	store := &hookStore{}
	list := &ingestlist.ListService{
		Enabled: true, FolderIDs: map[string]string{"INBOX": "inbox"},
		Factory: func(context.Context) (ingestlist.HeaderRangeClient, error) { return c, nil },
		Cursors: listAcceptanceCursor{}, ES: store,
	}
	cfg := DefaultConfig()
	if cfg.ES.Enabled {
		t.Fatal("list writes enabled by default")
	}
	cfg.Enabled = true
	s := NewService(cfg, "a", "INBOX", "inbox", nil, nil, nil)
	BindList(s, nil, list)
	w := request(s, "/preview/list?folder=INBOX&limit=1")
	if w.Code != 200 || len(c.commands) != 2 || c.commands[0] != "headers" || c.commands[1] != "close" || store.calls != 0 {
		t.Fatalf("status=%d commands=%v writes=%d body=%s", w.Code, c.commands, store.calls, w.Body.String())
	}
}

type listAcceptanceCursor struct{}

func (listAcceptanceCursor) LoadEpoch(context.Context, string, string) (ingestlist.CursorEpoch, error) {
	return ingestlist.CursorEpoch{}, nil
}
