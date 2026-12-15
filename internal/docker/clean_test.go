package docker

import (
	"testing"

	"github.com/docker/docker/api/types"
)

func TestCleanKeepsTheVMImageAndRollbackCopies(t *testing.T) {
	for _, tags := range [][]string{{ManagedImage + ":latest"}, {ManagedImage}, {"godockerhv-rollback/web-app:prev"}, {"nginx:alpine", ManagedImage + ":old"}} {
		if !keptImage(tags) {
			t.Errorf("%v offered for removal", tags)
		}
	}
	if keptImage([]string{"nginx:alpine"}) {
		t.Errorf("an ordinary image is kept")
	}
}

func TestCleanNeverOffersVMsStacksOrHelpers(t *testing.T) {
	vm := types.Container{Names: []string{"/DEB13WS"}, State: "exited", Mounts: []types.MountPoint{{Destination: "/lin_data"}}}
	stack := types.Container{Names: []string{"/web-db-1"}, State: "exited", Labels: map[string]string{labelComposeProject: "web"}}
	helper := types.Container{Names: []string{"/godockerhv-netd"}, State: "exited"}
	running := types.Container{Names: []string{"/proba"}, State: "running"}
	for _, c := range []types.Container{vm, stack, helper, running} {
		if cleanableStopped(c) {
			t.Errorf("%s would be removed", c.Names[0])
		}
	}
	leftover := types.Container{Names: []string{"/elated_moser"}, State: "exited", Image: ManagedImage}
	created := types.Container{Names: []string{"/proba"}, State: "created"}
	for _, c := range []types.Container{leftover, created} {
		if !cleanableStopped(c) {
			t.Errorf("%s would be kept", c.Names[0])
		}
	}
}
