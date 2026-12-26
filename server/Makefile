BINARY := taphabit
VERSION := 2.0.0

.PHONY: build build-linux test vet run tidy

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o ./bin/$(BINARY) ./cmd/taphabit

# 3020M / Ubuntu Server 用这个产物
build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
		go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" \
		-o ./dist/$(BINARY)-linux-amd64 ./cmd/taphabit
	@sha256sum ./dist/$(BINARY)-linux-amd64

# 交叉编译到 ARM 小主机时：
# GOARCH=arm64（或 arm GOARM=7）

test:
	go test ./...

vet:
	go vet ./...

run:
	go run ./cmd/taphabit

tidy:
	go mod tidy
