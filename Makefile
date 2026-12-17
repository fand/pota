# Build to a temp file and rename, so a running daemon keeps its old binary
install:
	go build -o $(HOME)/.local/bin/.pota.new .
	mv $(HOME)/.local/bin/.pota.new $(HOME)/.local/bin/pota

test:
	go test ./...

.PHONY: install test
