package autodiscover

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

func TestJMAPSessionCandidatesFromEmail(t *testing.T) {
	resolver := srvFunc(func() { t.Fatal("disabled discovery reached DNS") })
	got, err := JMAPSessionCandidates(t.Context(), "alex@Example.Test", "", resolver)
	if got != nil || !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatalf("candidates = %v, %v", got, err)
	}
}

func TestJMAPSessionCandidatesWithoutSRV(t *testing.T) {
	resolver := fakeResolver{"jmap.tcp.example.test": {{Target: ".", Port: 0}}}
	for _, email := range []string{"alex@example.test", "not-an-address"} {
		got, err := JMAPSessionCandidates(t.Context(), email, "", resolver)
		if got != nil || !errors.Is(err, providers.ErrProviderDisabled) {
			t.Fatalf("email %q: candidates = %v, %v", email, got, err)
		}
	}
}

func TestJMAPSessionCandidatesFromServer(t *testing.T) {
	for _, server := range []string{
		"https://api.example.test/jmap/session", "http://192.168.1.20:8080/jmap/session",
		"api.example.test/jmap/session", "Mail.Example.Test", "192.168.1.20:8080",
		"[2001:db8::1]:8443", "2001:db8::1", "ftp://mail.example.test/",
		"https:///jmap", "mail.example.test:0", "mail.example.test:99999", "alex@mail.example.test",
	} {
		got, err := JMAPSessionCandidates(t.Context(), "alex@example.test", server, fakeResolver{})
		if got != nil || !errors.Is(err, providers.ErrProviderDisabled) {
			t.Errorf("server %q: candidates = %v, %v", server, got, err)
		}
	}
}

// Disabled discovery rejects even an explicit server without resolving DNS.
func TestJMAPSessionCandidatesServerSkipsDNS(t *testing.T) {
	var looked bool
	resolver := srvFunc(func() { looked = true })
	if _, err := JMAPSessionCandidates(t.Context(), "alex@example.test", "mail.example.test", resolver); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	if looked {
		t.Fatal("disabled discovery looked up DNS")
	}
}

type srvFunc func()

func (f srvFunc) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	f()
	return "", nil, nil
}
