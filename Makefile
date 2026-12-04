.PHONY: build build-windows test check
build:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/baoctl ./cmd/baoctl
build-windows:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o dist/baoctl-windows-amd64.exe ./cmd/baoctl
test:
	go test -race ./...
check:
	go vet ./...
	go test -race ./...
