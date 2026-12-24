# The tag keeps the GPL grammars of gotreesitter out of the binary.
TAGS    := gotreesitter_no_copyleft
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS := -s -w -X main.version=$(VERSION)
export CGO_ENABLED = 0

.PHONY: build install test race cover lint demo notices snapshot

build: # bin/shrews
	go build -trimpath -tags $(TAGS) -ldflags "$(LDFLAGS)" -o bin/ ./cmd/shrews

install:
	go install -trimpath -tags $(TAGS) -ldflags "$(LDFLAGS)" ./cmd/shrews

test:
	go test -tags $(TAGS) ./...

race:
	CGO_ENABLED=1 go test -race -tags $(TAGS) ./...

cover:
	go test -tags $(TAGS) -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

lint:
	test -z "$$(gofmt -l .)"
	go vet -tags $(TAGS) ./...
	golangci-lint run --build-tags $(TAGS)

demo: build # the graph page of the web site
	-bin/shrews scip # exact edges, if scip-go is installed
	bin/shrews graph -level file -html site/demo.html

notices: # licences of all modules in the program
	go list -deps -tags $(TAGS) -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/shrews | sort -u | \
	while read -r path version dir; do for f in "$$dir"/LICEN[SC]E* "$$dir"/COPYING* "$$dir"/NOTICE* "$$dir"/THIRD_PARTY*; do \
	if [ -f "$$f" ]; then printf '\n==== %s %s: %s\n\n' "$$path" "$$version" "$${f##*/}"; cat "$$f"; fi; done; done > NOTICES.txt

snapshot: # release archives in dist/, nothing is uploaded
	go run github.com/goreleaser/goreleaser/v2@v2.20.7 release --snapshot --clean
