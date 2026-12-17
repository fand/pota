# Build to a temp file and rename, so a running daemon keeps its old binary
install:
	go build -o $(HOME)/bin/.pota.new .
	mv $(HOME)/bin/.pota.new $(HOME)/bin/pota

test:
	go test ./...

.PHONY: install test
