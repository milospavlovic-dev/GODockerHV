package docker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/client"
)

func fakeDaemon(t *testing.T) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[]")) }))
	t.Cleanup(srv.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	return cli
}

func TestDeadHostDoesNotBlockTheOthers(t *testing.T) {
	good := fakeDaemon(t)
	hang := make(chan struct{})
	defer close(hang)
	m := NewClientManager()
	m.dial = func(sshHost, _ string) (*client.Client, error) {
		if sshHost == "dead" {
			<-hang
			return nil, errors.New("dead")
		}
		return good, nil
	}
	go m.Get("dead", "dead", "")
	got := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		_, err := m.Get("good", "good", "")
		got <- err
	}()
	select {
	case err := <-got:
		if err != nil {
			t.Errorf("Get(good): %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Get(good) waits for the dead host")
	}
}

func TestFailedDialIsRememberedForTheSameSettings(t *testing.T) {
	good := fakeDaemon(t)
	var dials atomic.Int32
	m := NewClientManager()
	m.dial = func(_, password string) (*client.Client, error) {
		dials.Add(1)
		if password == "right" {
			return good, nil
		}
		return nil, errors.New("refused")
	}
	for range 3 {
		if _, err := m.Get("h", "h", "wrong"); err == nil {
			t.Fatalf("Get with a wrong password worked")
		}
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("%d dials for 3 polls, want 1", n)
	}
	if _, err := m.Get("h", "h", "right"); err != nil {
		t.Errorf("corrected password still refused: %v", err)
	}
}

func TestChangedAddressNeverGetsTheOldMachine(t *testing.T) {
	old, now := fakeDaemon(t), fakeDaemon(t)
	release := make(chan struct{})
	m := NewClientManager()
	m.dial = func(sshHost, _ string) (*client.Client, error) {
		if sshHost == "new" {
			<-release
			return now, nil
		}
		return old, nil
	}
	got := make(chan *client.Client, 1)
	go func() {
		cli, _ := m.Get("lab", "new", "")
		got <- cli
	}()
	// A poll that still reads the old settings, during the new dial.
	if cli, err := m.Get("lab", "old", ""); err != nil || cli != old {
		t.Fatalf("Get(old) = %p, %v", cli, err)
	}
	close(release)
	if cli := <-got; cli != now {
		t.Errorf("the new address got another machine")
	}
	if cli, err := m.Get("lab", "new", ""); err != nil || cli != now {
		t.Errorf("later Get(new) = %p, %v; want the new machine", cli, err)
	}
}

func TestForgetClientDropsOnlyThatConnection(t *testing.T) {
	dead, other := fakeDaemon(t), fakeDaemon(t)
	m := NewClientManager()
	m.clients[hostKey{name: "a"}], m.clients[hostKey{name: "b"}] = dead, other
	m.ForgetClient(dead)
	if m.clients[hostKey{name: "a"}] != nil || m.clients[hostKey{name: "b"}] != other {
		t.Errorf("left %v, want only b", m.clients)
	}
}
