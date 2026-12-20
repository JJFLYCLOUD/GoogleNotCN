# Build
BINARY := GoogleNotCN
VERSION ?= dev
GO ?= go
LDFLAGS := -s -w -X googlenotcn/internal/cli.Version=$(VERSION)

.PHONY: build build-linux-amd64 build-linux-arm64 test vet check clean install

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/GoogleNotCN

build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-amd64 ./cmd/GoogleNotCN

build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/$(BINARY)-linux-arm64 ./cmd/GoogleNotCN

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

check: test vet

clean:
	rm -rf bin dist

# Installs the binary and the repository data snapshot. Runtime data is fixed at /opt/GoogleNotCN.
install: build
	install -Dm755 bin/$(BINARY) /usr/local/bin/$(BINARY)
	install -d /opt/GoogleNotCN
	cp -a data/. /opt/GoogleNotCN/
