package server

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/mail"
)

// feedIngestNotifications subscribes only to the in-process event bus. UserID
// covers local-profile events; AccountIDs covers account-only events. The feed
// adds no watcher or connection, filters folders, and coalesces pending wakeups.
func feedIngestNotifications(ctx context.Context, events *mail.EventBus, account, folder string, notify chan<- struct{}) func() {
	sub := events.SubscribeFor(mail.SubscribeOptions{UserID: "default", AccountIDs: []string{account}, Types: []mail.EventType{mail.EventNewMail, mail.EventIDLEFolderStatus}})
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer sub.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case <-sub.Ready():
				for _, ev := range sub.Take() {
					if ev.AccountID == account && (ev.FolderID == "" || ev.FolderID == folder) {
						select {
						case notify <- struct{}{}:
						default:
						}
					}
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}
