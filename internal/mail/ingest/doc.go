// Package ingest drives header-only incremental IMAP sync through a Sink.
//
// Red lines: never write flags (including Seen), fetch bodies, advance reader
// sync state, open connections, or own an IDLE watcher or reconnect loop.
// The caller supplies a connected imap.Client and notifications from its
// existing SyncOrchestrator watcher; notifications are triggers only.
//
// Sink acknowledgement means all downstream writes, including events, are
// durable. Delivery is at least once. Cursor commits follow acknowledgements;
// a failed message blocks commits past it while later messages still dispatch.
// A backpressured batch is replayed in UID order with no cursor commit until
// it completes. A crash inside that batch can replay acknowledged messages.
// One driver must own each account/folder; cross-process fencing is out of scope.
package ingest
