package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunApplicationStartsServerOnlyWithoutArguments(t *testing.T) {
	serverStarts := 0
	if code := runApplication(t.Context(), nil, &bytes.Buffer{}, &bytes.Buffer{}, func() { serverStarts++ }); code != 0 || serverStarts != 1 {
		t.Fatalf("server dispatch = code:%d starts:%d", code, serverStarts)
	}
	for _, args := range [][]string{{"unexpected"}, {"test", "invalid"}, {"help", "extra"}} {
		var stdout, stderr bytes.Buffer
		serverStarts = 0
		code := runApplication(t.Context(), args, &stdout, &stderr, func() { serverStarts++ })
		if code != 2 || serverStarts != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unknown command") || !strings.Contains(stderr.String(), "gofer help") {
			t.Fatalf("Run(%v) = code:%d starts:%d stdout:%q stderr:%q", args, code, serverStarts, stdout.String(), stderr.String())
		}
	}
}

func TestRunApplicationPrintsHelpWithoutStartingServer(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		var stdout, stderr bytes.Buffer
		started := false
		code := runApplication(t.Context(), []string{arg}, &stdout, &stderr, func() { started = true })
		if code != 0 || started || stderr.Len() != 0 || strings.Contains(stdout.String(), "gofer auth") || !strings.Contains(stdout.String(), "gofer storage compress") {
			t.Fatalf("Run(%s) = code:%d started:%t stdout:%q stderr:%q", arg, code, started, stdout.String(), stderr.String())
		}
	}
}

func TestRunApplicationDispatchesStorageBeforeServerStartup(t *testing.T) {
	var stdout, stderr bytes.Buffer
	started := false
	if code := runApplication(t.Context(), []string{"storage"}, &stdout, &stderr, func() { started = true }); code != 2 || started || !strings.Contains(stderr.String(), "disabled in the single-account runtime") {
		t.Fatalf("storage dispatch: code=%d started=%v stderr=%q", code, started, stderr.String())
	}
}
