#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
mkdir -p bin
go build -o bin/ticket-core ./cmd/ticket-core
go build -o bin/notify-worker ./cmd/notify-worker

./bin/ticket-core &
core_pid=$!
./bin/notify-worker &
worker_pid=$!

term() {
  kill -TERM "$core_pid" "$worker_pid" 2>/dev/null || true
  wait "$core_pid" 2>/dev/null || true
  wait "$worker_pid" 2>/dev/null || true
  exit 0
}
trap term TERM INT

# Keep the ticket API up if the notification worker exits.
while kill -0 "$core_pid" 2>/dev/null; do
  sleep 0.2
done
kill -TERM "$worker_pid" 2>/dev/null || true
wait || true
