package vm

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestUpdateNetworksKeepsEveryConcurrentChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "networks.json")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := UpdateNetworks(path, func(nets []Network) ([]Network, error) {
				return append(nets, Network{Name: fmt.Sprintf("n%d", i), McastAddr: "239.1.1.1", McastPort: 5000 + i}), nil
			})
			if err != nil {
				t.Errorf("update %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	custom, err := readCustomNetworks(path)
	if err != nil {
		t.Fatalf("reading: %v", err)
	}
	if len(custom) != 20 {
		t.Errorf("%d custom networks saved, want 20", len(custom))
	}
}

func TestUpdateNetworksLeavesADamagedFileAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "networks.json")
	damaged := []byte(`[{"name":"lab","mcast_addr":"239.1.1.1"`)
	if err := os.WriteFile(path, damaged, 0o644); err != nil {
		t.Fatalf("writing: %v", err)
	}
	err := UpdateNetworks(path, func(nets []Network) ([]Network, error) {
		return append(nets, Network{Name: "new"}), nil
	})
	if err == nil {
		t.Errorf("a damaged networks.json was read as empty and overwritten")
	}
	if got, _ := os.ReadFile(path); string(got) != string(damaged) {
		t.Errorf("the damaged file was changed to %q", got)
	}
}
