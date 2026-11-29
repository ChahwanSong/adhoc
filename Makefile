GO      ?= go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
ARCHES  := amd64 arm64

.PHONY: build test e2e perf lint dist clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/adhoc ./cmd/adhoc
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fakeclaude ./cmd/fakeclaude

test:
	$(GO) test ./...

e2e:
	$(GO) test -tags e2e -count=1 ./internal/e2e/...

# perf runs the v0.9 resource check (TestPerf20Sessions, about two
# minutes): 20 sessions under hook load, numbers in the -v log.
perf:
	$(GO) test -tags e2e,perf -count=1 -timeout 20m -v -run 'TestPerf20Sessions' ./internal/e2e/

lint:
	$(GO) vet ./...

dist:
	rm -rf dist && mkdir -p dist
	set -e; for arch in $(ARCHES); do \
		name=adhoc_$(VERSION)_linux_$$arch; \
		mkdir -p dist/$$name; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$name/adhoc ./cmd/adhoc; \
		tar -C dist/$$name -czf dist/$$name.tar.gz adhoc; \
		rm -rf dist/$$name; \
	done
	cd dist && sha256sum *.tar.gz > checksums.txt

clean:
	rm -rf bin dist
