.PHONY: test build

test:
	go test ./...

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o waga ./cmd/waga

.PHONY: release test-install
export VERSION

release:
	bash scripts/release.sh

test-install:
	bash tests/install.sh
