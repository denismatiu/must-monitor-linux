VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
ARCHS   ?= amd64 arm64 arm
LDFLAGS  = -s -w -X main.version=$(VERSION)

.PHONY: build demo test dist clean

build: ## binary for this computer
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o must-monitor ./cmd/must-monitor

demo: build ## dashboard with a simulated inverter on http://localhost:8080/
	./must-monitor -demo

test:
	go vet ./...
	go test -race ./...

dist: ## Linux packages, ready to install: dist/must-monitor-linux-ARCH.tar.gz
	@set -e; for arch in $(ARCHS); do \
		dir=must-monitor-linux-$$arch; rm -rf dist/$$dir; mkdir -p dist/$$dir/docs; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch GOARM=7 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$dir/must-monitor ./cmd/must-monitor; \
		cp README.md LICENSE NOTICE deploy/* dist/$$dir/; \
		for m in go.bug.st/serial golang.org/x/sys; do echo "== $$m"; cat "$$(go list -m -f "{{.Dir}}" $$m)/LICENSE"; echo; done > dist/$$dir/THIRD_PARTY_LICENSES; cp docs/*.md dist/$$dir/docs/; \
		tar -C dist -czf dist/$$dir.tar.gz $$dir; echo dist/$$dir.tar.gz; \
	done

clean:
	rm -rf dist must-monitor
