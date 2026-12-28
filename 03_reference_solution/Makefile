.PHONY: build run test

build:
	mkdir -p bin
	go build -o bin/ticket-core ./cmd/ticket-core
	go build -o bin/notify-worker ./cmd/notify-worker

run: build
	bash run.sh

test:
	go test ./...
