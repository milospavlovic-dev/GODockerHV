package docker

import (
	"path"
	"testing"

	"github.com/distribution/reference"
)

func TestRollbackRefsAreValidAndKeptApartPerStack(t *testing.T) {
	for _, c := range [][2]string{{"web", "app"}, {"web_", "app"}, {"a-b", "c"}, {"a", "b-c"}, {"web", "a..b"}, {"web", "Db_"}} {
		ref := rollbackRef(c[0], c[1])
		if _, err := reference.ParseNormalizedNamed(ref); err != nil {
			t.Errorf("rollbackRef(%q, %q) = %q is not a valid image reference: %v", c[0], c[1], ref, err)
		}
	}
	if rollbackRef("a-b", "c") == rollbackRef("a", "b-c") {
		t.Errorf("stacks a-b and a share a rollback tag")
	}
	glob := rollbackRepo + "/" + refComponent("web") + "/*"
	name := rollbackRef("web-app", "db")
	name = name[:len(name)-len(":prev")]
	if ok, _ := path.Match(glob, name); ok {
		t.Errorf("stack web's filter %q matches stack web-app's %q", glob, name)
	}
}

func TestParseComposeImagesSkipsWarnings(t *testing.T) {
	got, err := parseComposeImages("time=... level=warning msg=\"the {X} variable is not set\"\n{\n  \"services\": {\"app\": {\"image\": \"app:v2\"}, \"built\": {\"build\": {}}}\n}\ntrailing\n")
	if err != nil || len(got) != 2 || got["app"] != "app:v2" || got["built"] != "" {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := parseComposeImages("no such file"); err == nil {
		t.Errorf("output without a configuration was accepted")
	}
}
