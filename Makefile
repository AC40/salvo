# Salvo build. `make` builds the agent for Linux, puts it inside the CLI, and
# builds the CLI for this computer into bin/salvo.

VERSION := $(shell cat VERSION)
PKG     := github.com/AC40/salvo
# The agent's version is a hash of its source. A server gets a new agent only
# when the agent's code changed, not at every new build of the CLI.
AGENT_SRC     := $(shell find cmd/salvo-agent internal/agent internal/agentapi -name '*.go' -not -name '*_test.go' | sort)
AGENT_VERSION := $(VERSION)+$(shell cat $(AGENT_SRC) | shasum -a 256 | cut -c1-10)
GO      ?= go
BIN     := internal/agentbin/bin

.PHONY: all agent cli test vet fmt clean dist notices universal release app install

all: cli

agent:
	@mkdir -p .build $(BIN)
	@for arch in amd64 arm64; do \
		GOOS=linux GOARCH=$$arch CGO_ENABLED=0 $(GO) build -trimpath \
			-ldflags "-s -w -X $(PKG)/internal/agent.Version=$(AGENT_VERSION)" \
			-o .build/salvo-agent-linux-$$arch ./cmd/salvo-agent || exit 1; \
		gzip -9 -c .build/salvo-agent-linux-$$arch > $(BIN)/salvo-agent-linux-$$arch.gz || exit 1; \
	done
	@echo "$(AGENT_VERSION)" > $(BIN)/VERSION
	@echo "agent $(AGENT_VERSION)"

cli: agent
	@$(GO) build -trimpath -ldflags "-s -w -X $(PKG)/internal/cli.Version=$(VERSION)" -o bin/salvo ./cmd/salvo
	@echo "bin/salvo $(VERSION)"

# The CLI for macOS and Linux, one archive per target, in dist/.
CLI_BUILD = CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w -X $(PKG)/internal/cli.Version=$(VERSION)"
dist: agent notices
	@for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do \
		os=$${target%/*}; arch=$${target#*/}; out=dist/salvo-$$os-$$arch; \
		mkdir -p $$out; \
		GOOS=$$os GOARCH=$$arch $(CLI_BUILD) -o $$out/salvo ./cmd/salvo || exit 1; \
		cp LICENSE dist/THIRD_PARTY_NOTICES.txt $$out/; \
		COPYFILE_DISABLE=1 tar --no-xattrs -czf $$out.tar.gz -C $$out salvo LICENSE THIRD_PARTY_NOTICES.txt || exit 1; \
		echo "$$out.tar.gz"; \
	done

# The licenses of the Go code that is inside the CLI and the agent.
notices:
	@mkdir -p dist
	@./scripts/notices.sh > dist/THIRD_PARTY_NOTICES.txt

# The CLI for both kinds of Mac in one file. The app carries it. Needs macOS.
universal: agent
	@mkdir -p .build
	@for arch in arm64 amd64; do \
		GOOS=darwin GOARCH=$$arch $(CLI_BUILD) -o .build/salvo-darwin-$$arch ./cmd/salvo || exit 1; \
	done
	@lipo -create -output .build/salvo-universal .build/salvo-darwin-arm64 .build/salvo-darwin-amd64
	@echo ".build/salvo-universal $(VERSION)"

# Everything that a GitHub release holds, in dist/. Needs macOS and Xcode.
release: dist
	cd app && ./build.sh dist
	cp app/dist/Salvo.dmg app/dist/Salvo-macos.zip dist/
	cd dist && shasum -a 256 *.tar.gz Salvo.dmg Salvo-macos.zip THIRD_PARTY_NOTICES.txt > checksums.txt
	@cat dist/checksums.txt

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -l -w cmd internal

app: cli
	cd app && ./build.sh

# Put the CLI on the PATH: ~/.local/bin when it is there, else /usr/local/bin.
PREFIX ?= $(shell if echo "$$PATH" | tr ':' '\n' | grep -qx "$$HOME/.local/bin"; then echo "$$HOME/.local"; else echo /usr/local; fi)
install: cli
	@mkdir -p $(PREFIX)/bin
	@install -m 755 bin/salvo $(PREFIX)/bin/salvo
	@echo "installed $(PREFIX)/bin/salvo"

clean:
	$(GO) clean
	find .build dist $(BIN) -type f \( -name 'salvo*' -o -name VERSION \) -delete 2>/dev/null || true
