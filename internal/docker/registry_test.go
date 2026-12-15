package docker

import (
	"slices"
	"strings"
	"testing"
)

func TestParseHubTagsKeepsOrder(t *testing.T) {
	tags, err := parseHubTags(strings.NewReader(`{"count":3,"results":[{"name":"1.27-alpine"},{"name":"latest"},{"name":""}]}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !slices.Equal(tags, []string{"1.27-alpine", "latest"}) {
		t.Errorf("tags = %v", tags)
	}
}

func TestSortHitsPutsOfficialFirst(t *testing.T) {
	hits := []ImageHit{{Name: "apache/airflow", Stars: 640}, {Name: "httpd", Stars: 5000, Official: true}, {Name: "bitnami/apache", Stars: 900}}
	sortHits(hits)
	if hits[0].Name != "httpd" || hits[1].Name != "bitnami/apache" {
		t.Errorf("order = %v", hits)
	}
}

func TestHubRepoNamesAreURLSafe(t *testing.T) {
	for _, ok := range []string{"nginx", "bitnami/apache", "linuxserver/nextcloud", "a.b-c_d/x"} {
		if err := ValidateHubRepo(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Nginx", "a/b/c", "../x", "a?b", "nginx:latest", "/x"} {
		if ValidateHubRepo(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
