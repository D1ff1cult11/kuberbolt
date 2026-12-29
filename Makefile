.PHONY: build test vet

build:
	go build -o bin/kuberbolt ./cmd/kuberbolt

test:
	go test -race -v ./...

vet:
	go vet ./...
