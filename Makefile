.PHONY: test build

test:
	go test ./...

build:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o waga ./cmd/waga

.PHONY: release publish test-install
export VERSION DRY_RUN

release:
	bash scripts/release.sh

publish:
	bash scripts/publish.sh

test-install:
	bash tests/install.sh
	bash tests/publish.sh
