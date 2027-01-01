package worker

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/jason3012/relay/internal/netguard"
)

// Through a proxy, the guard would check the proxy's address instead.
func TestClientIgnoresProxySettings(t *testing.T) {
	if newClient(netguard.Guard{}, 1).Transport.(*http.Transport).Proxy != nil {
		t.Error("the client may use a proxy")
	}
}

func TestErrorsRevealNothingAboutTheNetwork(t *testing.T) {
	blocked := describe(fmt.Errorf("dial tcp 10.0.0.5:80: %w", netguard.ErrBlocked))
	missing := describe(&net.DNSError{Name: "db.internal", Server: "10.96.0.10:53", IsNotFound: true})
	if blocked.Error() != missing.Error() {
		t.Errorf("a private name says %q and a missing one %q", blocked, missing)
	}
	for _, err := range []error{
		blocked, missing,
		describe(&net.DNSError{Name: "db.internal", Server: "10.96.0.10:53", IsTemporary: true}),
		describe(errors.New("read tcp 10.0.0.7:5123->10.0.0.5:80: broken pipe")),
	} {
		if strings.Contains(err.Error(), "10.") || strings.Contains(err.Error(), "internal") {
			t.Errorf("reveals an address: %v", err)
		}
	}
}
