.PHONY: build run test

build:
	mkdir -p bin
	go build -o bin/ticketd ./cmd/ticketd

run: build
	./bin/ticketd

test:
	go test ./...
