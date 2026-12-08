# Common tasks. The checks are those of CLAUDE.md.

.PHONY: build check gif

build:
	go build -o bin/osmo-sync ./cmd/osmo-sync

check:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test ./...
	GOOS=linux go build ./... && GOOS=windows go build ./...
	go build ./...

# docs/tui.gif: the terminal UI on the simulated camera (needs vhs).
gif: build
	@command -v vhs >/dev/null || { echo "vhs is needed: https://github.com/charmbracelet/vhs"; exit 1; }
	vhs docs/tui.tape
