# tildoc developer tasks
GO      ?= go
BIN     := bin/tildoc
VERSION := $(shell git describe --tags --long --always --dirty 2>/dev/null || echo dev)
TESTPG  := postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable

.PHONY: build web test test-changed test-full e2e vet clean

build:
	$(GO) build -trimpath -ldflags "-X github.com/tildoc/tildoc/internal/version.Version=$(VERSION)" -o $(BIN) ./cmd/tildoc

web:
	cd web && npm ci && npm run build

vet:
	$(GO) vet ./...

# unit + integration tests (starts a PostgreSQL container via Docker)
# Go's test cache reruns only packages whose code or dependencies changed
test:
	TILDOC_TEST_REQUIRE_DB=1 $(GO) test ./...

# the suites the current change needs (--list: only name them; BASE: compare with)
test-changed:
	scripts/test-changed.sh --base $(or $(BASE),main) $(ARGS)

# every suite, nothing from a cache
test-full:
	TILDOC_TEST_REQUIRE_DB=1 $(GO) test -count=1 ./...
	cd plugins/tildoc-text && $(GO) test -count=1 ./...
	cd plugins/tildoc-ocr && $(GO) test -count=1 ./...
	cd web && npm test
	test/e2e/run.sh
	test/ui/run.sh
	test/e2e/compose.sh

# real clients (aws-cli, rclone s3/webdav/sftp) against a running build
e2e:
	test/e2e/run.sh

clean:
	rm -rf bin
