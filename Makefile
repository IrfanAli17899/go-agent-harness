BIN ?= harness
GOBIN ?= $(shell go env GOBIN)
ifeq ($(GOBIN),)
GOBIN := $(shell go env GOPATH)/bin
endif

.PHONY: build install test

build:
	go build -o $(BIN) ./cmd/cli

install:
	go build -o $(GOBIN)/$(BIN) ./cmd/cli
	@echo "installed $(GOBIN)/$(BIN)"

test:
	go test ./...
