package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

func TestAHelperIsReplacedToTheEndWithoutItsCaller(t *testing.T) {
	ctx, gone := context.WithCancel(t.Context())
	var did []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch base := path.Base(r.URL.Path); {
		case r.Method == http.MethodGet && base == "json":
			w.Write([]byte(`{"Id":"old","State":{"Running":true},"Config":{"Labels":{}}}`))
		case r.Method == http.MethodPost && base == "create":
			gone()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"Id":"new"}`))
		case r.Method == http.MethodPost:
			did = append(did, base)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete:
			did = append(did, "remove "+base)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	spec := helperSpec{name: "helper", versionLabel: "v", binaryLabel: "b", cmd: "x", volume: "vol"}
	if err := ensureHelper(ctx, cli, spec, "/bin/app", "2", func(*container.HostConfig) {}); err != nil {
		t.Errorf("ensureHelper: %v", err)
	}
	if want := []string{"remove helper-new", "remove helper", "rename", "start"}; !slices.Equal(did, want) {
		t.Errorf("did %v, want %v", did, want)
	}
}
