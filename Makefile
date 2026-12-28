# 使用 mise.toml 固定的 Go 版本，构建产物统一放在 dist 下。
GO ?= mise exec -- go

.PHONY: build run test vet

build:
	$(GO) build -o dist/grok-t3-bridge .

run:
	$(GO) run .

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...
