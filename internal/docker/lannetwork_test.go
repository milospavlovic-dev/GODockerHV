package docker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"testing"

	"github.com/docker/docker/client"
)

func TestLANNetworkMovesOnlyOffACardThatIsGone(t *testing.T) {
	for _, c := range []struct {
		name           string
		usable, linked bool
		id             string
		want           []string
	}{
		{"a VPN beside a working card", false, true, "old", nil},
		{"a second card beside a working one", true, true, "old", nil},
		{"only a VPN is left", false, false, "", nil},
		{"the card was replaced", true, false, "new", []string{"remove old", "create godockerhv-lan"}},
	} {
		var did []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch base := path.Base(r.URL.Path); {
			case r.Method == http.MethodPost:
				var body struct{ Name string }
				json.NewDecoder(r.Body).Decode(&body)
				did = append(did, "create "+body.Name)
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"Id":"new"}`))
			case r.Method == http.MethodDelete:
				did = append(did, "remove "+base)
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodGet && base == "godockerhv-lan":
				w.Write([]byte(`{"Id":"old","Options":{"parent":"eth0"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"message":"not found"}`))
			}
		}))
		defer srv.Close()
		cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+srv.Listener.Addr().String()), client.WithVersion("1.47"))
		if err != nil {
			t.Fatal(err)
		}
		id, err := ensureLAN(t.Context(), cli, "eth1", c.usable, func(string) bool { return c.linked })
		if id != c.id || (err != nil) != (c.id == "") || !slices.Equal(did, c.want) {
			t.Errorf("%s: %q, %v, %v; want %v", c.name, id, err, did, c.want)
		}
	}
}

func TestCardWorksOnlyForAFreeConnectedCard(t *testing.T) {
	if cardWorks("lo") || cardWorks("no-such-card") {
		t.Errorf("lo or a missing card is taken for a working one")
	}
}
