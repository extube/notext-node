# A2A conversations hub — Go service

BINARY := /tmp/opencode/a2ahub-server

.PHONY: build run migrate test vet fmt tidy clean

build:
	go build -o $(BINARY) ./cmd/server

run: build
	$(BINARY)

migrate:
	go run ./cmd/migrate

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -l .

tidy:
	go mod tidy

clean:
	rm -f $(BINARY) tasks.db tasks.db-shm tasks.db-wal
