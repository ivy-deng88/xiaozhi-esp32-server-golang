GO_TOOLCHAIN ?= go1.24.11
GOPROXY ?= https://goproxy.cn,direct
GO := GOTOOLCHAIN=$(GO_TOOLCHAIN) GOPROXY=$(GOPROXY) go

.PHONY: go-version deps test test-discussion test-manager build

go-version:
	@$(GO) version

deps:
	$(GO) mod download

test:
	$(GO) test ./...

test-discussion:
	$(GO) test ./internal/domain/discussion -count=1

test-manager:
	cd manager/backend && $(GO) test ./... -count=1

build:
	$(GO) build -o xiaozhi_server ./cmd/server/
