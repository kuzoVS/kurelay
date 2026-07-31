.PHONY: test build clean

test:
	go test ./...
	go vet ./...

build: test
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist/kuzrelay-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/kuzrelay-linux-arm64 .

clean:
	rm -rf dist
