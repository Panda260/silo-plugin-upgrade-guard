.PHONY: build test check notices audit dist dev clean

PLATFORMS = linux/amd64 linux/arm64 darwin/arm64 freebsd/amd64 freebsd/arm64
VERSION  ?= $(shell python3 -c 'import json; print(json.load(open("manifest.json"))["version"])')
GOFLAGS  := -mod=readonly -buildvcs=false
GOWORK   := off
export GOFLAGS GOWORK

GOBUILD = CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)"

build:
	$(GOBUILD) -o plugin .

test:
	python3 -m unittest discover -s scripts -p 'test_*.py'
	go test -race ./...

check: test
	go vet ./...
	test -z "$$(gofmt -l .)"
	python3 scripts/notices.py --check

# Rewrites the licenses of the linked modules after a dependency update.
notices:
	python3 scripts/notices.py

# Scans the plugin binary at symbol level. The pinned govulncheck must be
# built with the module's Go toolchain to read its sources. Findings that
# can't be fixed here are listed, with reasons, in
# scripts/known_vulnerabilities.json; anything else fails.
audit:
	mkdir -p .build
	GOTOOLCHAIN=$$(go env GOVERSION) GOFLAGS= go run golang.org/x/vuln/cmd/govulncheck@v1.8.0 -scan symbol -format json . > .build/govulncheck.json
	python3 scripts/audit.py .build/govulncheck.json

# Names the binaries as Silo's release workflow does.
dist:
	mkdir -p dist
	set -e; for platform in $(PLATFORMS); do \
		GOOS=$${platform%/*} GOARCH=$${platform#*/} $(GOBUILD) -o dist/plugin-$${platform%/*}-$${platform#*/} .; \
	done
	cd dist && sha256sum plugin-* > checksums.txt

# The admin page at http://127.0.0.1:8098/instances
dev:
	DEV_ADDR=127.0.0.1:8098 go test ./internal/instances -run TestDevServer -timeout 0 -v

clean:
	rm -rf dist
