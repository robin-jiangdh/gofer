package ingest

import (
	"context"
	"reflect"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestStage6VanishedUIDDoesNotBlockLaterMessages(t *testing.T) {
	d, _, cursors, _ := fixture(t, messages(5, 9), messages(20))
	var got []uint32
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		got = append(got, m.RemoteUID)
		return nil
	})
	for range 2 {
		if err := d.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if highest(t, cursors) != 20 || !reflect.DeepEqual(got, []uint32{5, 9, 20}) {
		t.Fatalf("sparse window cursor=%d dispatch=%v", highest(t, cursors), got)
	}
}
