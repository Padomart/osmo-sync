# Common tasks. The checks are those of CLAUDE.md.

.PHONY: build check gif licenses

build:
	go build -o bin/osmo-sync ./cmd/osmo-sync

check:
	test -z "$$(gofmt -l .)"
	go vet ./...
	go test ./...
	GOOS=linux go build ./... && GOOS=windows go build ./...
	go build ./...
	go run ./internal/tools/golicenses -check

# THIRD_PARTY_LICENSES_GO: the licenses of the Go modules linked into the binaries.
# Run after changing go.mod; CI fails while the file is out of date.
licenses:
	go run ./internal/tools/golicenses

# docs/tui.gif: the terminal UI on the simulated camera (needs vhs).
gif: build
	@command -v vhs >/dev/null || { echo "vhs is needed: https://github.com/charmbracelet/vhs"; exit 1; }
	vhs docs/tui.tape
