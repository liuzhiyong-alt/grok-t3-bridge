# 使用 mise 固定的工具链，应用构建包含启动器与连接器。
GO ?= mise exec -- go
.PHONY: build run test vet dmg race
build:
	mise exec -- ./scripts/build.sh
run: build
	open "dist/Grok T3 Bridge.app"
dmg:
	mise exec -- ./scripts/build.sh dmg
test:
	$(GO) test ./...
race:
	$(GO) test -race ./...
vet:
	$(GO) vet ./...
