.PHONY: build test vet check installation dev-install

INSTALLED_DIR ?= $(HOME)/GODockerHV

# Shown next to the dashboard title and by --version, e.g. v1.1-5-g0f539ee
# (tag, commits since it, commit) or with -dirty for uncommitted changes.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS := -X main.version=$(VERSION)

# Static binaries: the same file also runs inside the godockerhv-netd
# container (Debian 13), whose glibc may be older than the build host's.
export CGO_ENABLED := 0

# Local dev binary (gitignored) — what `./dockerhv` in this repo runs.
build:
	go build -ldflags "$(LDFLAGS)" -o dockerhv ./cmd/dockerhv

test:
	go test ./...

vet:
	go vet ./...

check: vet test build

# Rebuilds Installation/dockerhv-linux-{amd64,arm64} + repackages the
# tarball. Binaries and tarball are build products and are not committed
# (gitignored) — each version would add ~10-17 MB to .git for good. Releases
# are git tags (vX.Y); an old version is rebuilt with
# `git checkout vX.Y && make installation`.
installation:
	GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o Installation/dockerhv-linux-amd64 ./cmd/dockerhv
	GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o Installation/dockerhv-linux-arm64 ./cmd/dockerhv
	chmod +x Installation/dockerhv-linux-amd64 Installation/dockerhv-linux-arm64
	tar czf GODockerHV-Installation.tar.gz --owner=0 --group=0 --numeric-owner --mode='u+rwX,go=rX,-s' Installation/

# Rebuilds both places a dockerhv process actually gets launched from on
# this machine (see project_godockerhv_multiple_binaries memory) — the dev
# repo binary AND the installed copy the real desktop launcher points at.
# Copies the same amd64 binary install.sh itself would place there (rather
# than a second independent `go build`) so the two stay byte-identical and
# checksum verification after a fix doesn't have to account for incidental
# build-metadata differences. Does NOT touch the installed copy's
# config.json/vms/.
dev-install: build installation
	rm -f $(INSTALLED_DIR)/dockerhv
	cp Installation/dockerhv-linux-amd64 $(INSTALLED_DIR)/dockerhv
	chmod +x $(INSTALLED_DIR)/dockerhv
