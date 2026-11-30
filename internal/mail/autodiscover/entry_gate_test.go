package autodiscover

import (
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"testing"
)

func TestStage6cJMAPDiscoveryEntry(t *testing.T) {
	// An explicit invented host must be rejected before DNS or HTTP.
	urls, err := JMAPSessionCandidates(t.Context(), "alex@example.test", "jmap.example.test", nil)
	if urls != nil || !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatalf("discovery = %v, %v", urls, err)
	}
}
