package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/registry"
	"github.com/docker/docker/client"
)

// ImageHit is one Docker Hub search result.
type ImageHit struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Stars       int    `json:"stars"`
	Official    bool   `json:"official"`
}

// searchAliases are official images people look for by another name:
// searching the key searches the value too.
var searchAliases = map[string]string{
	"apache":     "httpd",
	"apache2":    "httpd",
	"postgresql": "postgres",
	"mongodb":    "mongo",
	"elastic":    "elasticsearch",
	"rabbit":     "rabbitmq",
	"wp":         "wordpress",
}

// SearchImages searches Docker Hub through the host's own Docker daemon,
// so it uses that host's internet access and proxy settings. Official
// images first, then by stars.
func SearchImages(ctx context.Context, cli *client.Client, term string) ([]ImageHit, error) {
	terms := []string{term}
	if alias, ok := searchAliases[strings.ToLower(term)]; ok && alias != term {
		terms = append(terms, alias)
	}
	var hits []ImageHit
	seen := map[string]bool{}
	for i, t := range terms {
		res, err := cli.ImageSearch(ctx, t, registry.SearchOptions{Limit: 25})
		if err != nil {
			if i > 0 {
				continue
			}
			return nil, fmt.Errorf("searching Docker Hub for %q: %w", t, err)
		}
		for _, r := range res {
			if !seen[r.Name] {
				seen[r.Name] = true
				hits = append(hits, ImageHit{Name: r.Name, Description: r.Description, Stars: r.StarCount, Official: r.IsOfficial})
			}
		}
	}
	sortHits(hits)
	return hits, nil
}

func sortHits(hits []ImageHit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Official != hits[j].Official {
			return hits[i].Official
		}
		return hits[i].Stars > hits[j].Stars
	})
}

// hubRepoRe is a Docker Hub repository: "nginx" (an official image) or
// "namespace/name". It becomes part of a Docker Hub URL path.
var hubRepoRe = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)?$`)

// ValidateHubRepo checks a repository name before it goes into the
// Docker Hub tags URL.
func ValidateHubRepo(repo string) error {
	if !hubRepoRe.MatchString(repo) {
		return fmt.Errorf("%q is not a Docker Hub repository name", repo)
	}
	return nil
}

var hubClient = &http.Client{Timeout: 15 * time.Second}

// HubTags lists a Docker Hub repository's tags, most recently pushed
// first. Docker's own API has no tag listing, so this asks Docker Hub
// directly, from the machine this app runs on.
func HubTags(ctx context.Context, repo string) ([]string, error) {
	if err := ValidateHubRepo(repo); err != nil {
		return nil, err
	}
	ns, name, ok := strings.Cut(repo, "/")
	if !ok {
		ns, name = "library", repo
	}
	u := fmt.Sprintf("https://hub.docker.com/v2/namespaces/%s/repositories/%s/tags?page_size=100&ordering=last_updated",
		url.PathEscape(ns), url.PathEscape(name))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hubClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking Docker Hub for the tags of %s: %w", repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asking Docker Hub for the tags of %s: %s", repo, resp.Status)
	}
	return parseHubTags(io.LimitReader(resp.Body, 4<<20))
}

func parseHubTags(r io.Reader) ([]string, error) {
	var page struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	if err := json.NewDecoder(r).Decode(&page); err != nil {
		return nil, fmt.Errorf("reading Docker Hub's tag list: %w", err)
	}
	tags := make([]string, 0, len(page.Results))
	for _, t := range page.Results {
		if t.Name != "" {
			tags = append(tags, t.Name)
		}
	}
	return tags, nil
}
