package docker

import (
	"errors"
	"testing"
)

func TestOwnNetworkDeletedStopsTheStart(t *testing.T) {
	for _, n := range []string{LANNetworkName, RoutedNetworkName} {
		for _, again := range []bool{false, true} {
			if err := checkOwnNetworks("web", map[string]staleNet{n: {again: again}}); !errors.Is(err, ErrNetworkGone) {
				t.Errorf("%s (made again: %v): got %v, want ErrNetworkGone", n, again, err)
			}
		}
	}
	if err := checkOwnNetworks("web", map[string]staleNet{"bridge": {again: true}, "web_default": {}}); err != nil {
		t.Errorf("other networks: %v", err)
	}
}
