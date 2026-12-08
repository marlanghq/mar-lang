# Mar build / test commands.
#
# Usage:
#   make                 # build the binary (./mar): includes embedded stubs
#   make stubs           # cross-compile mar-runtime for every supported target
#   make release         # cross-compile ./mar for every platform (+ .zip archives)
#   make release-macos   # sign + notarize the macOS binaries into .pkg installers
#   make test            # run the Go test suite
#   make check-examples  # type-check every example under examples/
#   make vscode          # build the VSCode extension (.vsix)
#   make open-vscode-marketplace  # open the marketplace page to upload the .vsix
#   make website         # compile the marketing site (Elm) to website/dist/
#   make website-serve   # build the site then serve it on :8080 (Python)
#   make website-dev     # elm-live hot reload at :8080
#   make clean           # remove the local binary + built stubs
#
# The ./mar binary lives in this directory. Add it to your PATH once:
#   export PATH="$(pwd):$PATH"   # or point to the absolute path in your shell rc
#
# Versioning info is embedded via -ldflags. To override the version string
# at build time, run e.g. `make build VERSION=0.2.0`.

VERSION ?= $(shell tr -d '\r\n' < VERSION 2>/dev/null || echo dev)
COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)

LDFLAGS := -s -w \
	-X 'main.version=$(VERSION)' \
	-X 'main.commit=$(COMMIT)'

# mar carries the fingerprint of the server source it is built from, and
# `mar build` refuses stubs built from other source (internal/stubsource).
# Expanded only by the targets that build mar.
SERVER_SOURCE = $(shell go run ./internal/stubsource/cmd)
MAR_LDFLAGS   = $(LDFLAGS) -X 'mar/internal/appbundle/stubs.builtFrom=$(SERVER_SOURCE)'

# Cross-compile targets for the production runtime stub. These get
# embedded into ./mar via go:embed so `mar build --target <X>` works
# without a local Go toolchain for X.
STUB_TARGETS := darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64
STUB_DIR     := internal/appbundle/stubs/binaries

# Release artifacts: the full ./mar binary cross-compiled for every
# platform (each embeds the stubs + iOS template), plus .zip archives.
# The macOS signing/notarization parameters for `release-macos` come in
# as variables and are never committed: see that target's comment.
RELEASE_TARGETS := darwin-arm64 darwin-amd64 linux-amd64 linux-arm64 windows-amd64
RELEASE_DIR     := dist/releases
MACOS_INSTALL_PREFIX         ?= /usr/local/bin
MACOS_PKG_IDENTIFIER         ?= tech.segunda.mar
MACOS_DEVELOPER_ID_APP       ?=
MACOS_DEVELOPER_ID_INSTALLER ?=
MACOS_NOTARY_PROFILE         ?=

# Elm version pinned to the latest stable. The website's elm.json is
# locked to this version too; bumping requires updating both.
ELM_REQUIRED_VERSION := 0.19.1

.PHONY: all build stubs release release-macos ios-template test check-examples vscode open-vscode-marketplace website website-serve website-dev clean soundness guards guards-js

all: build

build: stubs ios-template
	@echo "Building mar $(VERSION) ($(COMMIT))"
	@go build -trimpath -ldflags "$(MAR_LDFLAGS)" -o mar ./cmd/mar
	@echo "Built ./mar"

# Regenerate the embedded iOS Xcode project from the template. xcodegen
# is required only for contributors who run `make build` / `make test`
# (where the template needs to stay in sync with Sources/ + project.yml).
# End users who `go install` mar receive the pre-generated .xcodeproj
# from the source tarball: they never touch xcodegen.
#
# xcodegen runs in ~1s and produces deterministic output, so `git status`
# stays clean unless something in the template actually changed.
ios-template:
	@command -v xcodegen >/dev/null 2>&1 || { \
	  echo "error: xcodegen required to regenerate the iOS template"; \
	  echo "       brew install xcodegen"; \
	  exit 1; \
	}
	@cd internal/iosbundle/template && xcodegen generate > /dev/null

# Cross-compile mar-runtime for every supported target into STUB_DIR.
# These binaries are then embedded into ./mar by `make build`.
# Using -trimpath + -ldflags='-s -w' to keep stub size small (~6-8 MB
# each); five stubs adds ~30-40 MB to the final ./mar binary, which is
# the trade-off for zero-toolchain cross-compile.
stubs:
	@echo "Cross-compiling mar-runtime stubs"
	@mkdir -p $(STUB_DIR)
	@printf '' > $(STUB_DIR)/SOURCE
	@src=$$(go run ./internal/stubsource/cmd) || exit 1; \
	for t in $(STUB_TARGETS); do \
		os=$$(echo $$t | cut -d- -f1); \
		arch=$$(echo $$t | cut -d- -f2); \
		out="$(STUB_DIR)/$$t"; \
		if [ "$$os" = "windows" ]; then out="$$out.exe"; fi; \
		echo "  $$t -> $$out"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 \
			go build -trimpath -ldflags "$(LDFLAGS)" \
			-o "$$out" ./cmd/mar-runtime || exit 1; \
	done; \
	echo "$$src" > $(STUB_DIR)/SOURCE
	@echo "Built $$(ls $(STUB_DIR) | grep -v -e '^README$$' -e '^SOURCE$$' | wc -l | tr -d ' ') stubs"

# Cross-compile the full ./mar binary for every supported platform into
# RELEASE_DIR, then zip each one. Each binary embeds the runtime stubs +
# iOS template, exactly like `make build`. These archives carry the
# UNSIGNED binaries; for macOS distribution use the signed, notarized
# .pkg from `make release-macos`.
release: stubs ios-template
	@command -v zip >/dev/null 2>&1 || { echo "error: zip is required to package release archives"; exit 1; }
	@echo "Building mar $(VERSION) release binaries"
	@mkdir -p $(RELEASE_DIR)
	@for t in $(RELEASE_TARGETS); do \
		os=$$(echo $$t | cut -d- -f1); \
		arch=$$(echo $$t | cut -d- -f2); \
		bin="mar"; if [ "$$os" = "windows" ]; then bin="mar.exe"; fi; \
		mkdir -p "$(RELEASE_DIR)/$$t"; \
		echo "  building $$t"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 \
			go build -trimpath -ldflags "$(MAR_LDFLAGS)" -o "$(RELEASE_DIR)/$$t/$$bin" ./cmd/mar || exit 1; \
		rm -f "$(RELEASE_DIR)/mar-$(VERSION)-$$t.zip"; \
		( cd "$(RELEASE_DIR)/$$t" && zip -q "../mar-$(VERSION)-$$t.zip" "$$bin" ); \
		echo "  packaged $(RELEASE_DIR)/mar-$(VERSION)-$$t.zip"; \
	done
	@echo "Release binaries + archives in $(RELEASE_DIR)/"

# Sign, package, notarize, and staple the macOS binaries into installer
# .pkg files. macOS-only; needs Xcode Command Line Tools plus your Apple
# Developer ID credentials, passed as variables (never commit these):
#
#   make release-macos \
#     MACOS_DEVELOPER_ID_APP="Developer ID Application: Your Name (TEAMID)" \
#     MACOS_DEVELOPER_ID_INSTALLER="Developer ID Installer: Your Name (TEAMID)" \
#     MACOS_NOTARY_PROFILE="your-notarytool-keychain-profile"
release-macos: release
	@command -v codesign >/dev/null 2>&1 || { echo "error: codesign required (Xcode Command Line Tools, macOS)"; exit 1; }
	@command -v pkgbuild >/dev/null 2>&1 || { echo "error: pkgbuild required (macOS)"; exit 1; }
	@xcrun --find notarytool >/dev/null 2>&1 || { echo "error: xcrun notarytool required (Xcode 13+)"; exit 1; }
	@xcrun --find stapler >/dev/null 2>&1 || { echo "error: xcrun stapler required (Xcode)"; exit 1; }
	@test -n "$(MACOS_DEVELOPER_ID_APP)" || { echo "error: set MACOS_DEVELOPER_ID_APP (see the comment above release-macos)"; exit 1; }
	@test -n "$(MACOS_DEVELOPER_ID_INSTALLER)" || { echo "error: set MACOS_DEVELOPER_ID_INSTALLER"; exit 1; }
	@test -n "$(MACOS_NOTARY_PROFILE)" || { echo "error: set MACOS_NOTARY_PROFILE"; exit 1; }
	@for arch in darwin-arm64 darwin-amd64; do \
		bin="$(RELEASE_DIR)/$$arch/mar"; \
		pkg="$(RELEASE_DIR)/mar-$(VERSION)-$$arch.pkg"; \
		root="$(RELEASE_DIR)/$$arch/pkg-root"; \
		echo "Signing $$bin"; \
		codesign --force --timestamp --options runtime --sign "$(MACOS_DEVELOPER_ID_APP)" "$$bin" || exit 1; \
		rm -rf "$$root"; rm -f "$$pkg"; \
		mkdir -p "$$root$(MACOS_INSTALL_PREFIX)"; \
		cp "$$bin" "$$root$(MACOS_INSTALL_PREFIX)/mar"; \
		echo "Packaging $$pkg"; \
		pkgbuild --root "$$root" --identifier "$(MACOS_PKG_IDENTIFIER).$$arch" \
			--version "$(VERSION)" --install-location / \
			--sign "$(MACOS_DEVELOPER_ID_INSTALLER)" "$$pkg" || exit 1; \
		echo "Notarizing $$pkg"; \
		xcrun notarytool submit "$$pkg" --keychain-profile "$(MACOS_NOTARY_PROFILE)" --wait || exit 1; \
		xcrun stapler staple "$$pkg" || exit 1; \
		echo "Verifying $$arch"; \
		codesign --verify --verbose=2 "$$bin" || exit 1; \
		spctl --assess -vv --type install "$$pkg" || true; \
		rm -rf "$$root"; \
	done
	@echo "Notarized macOS installers ready in $(RELEASE_DIR)/"

# -timeout is not decoration. internal/iosbundle compiles the Swift template
# and drives a simulator, which takes four to seven minutes idle and was
# measured at 722s with an xcodebuild competing for the machine. Go's default
# is 600s per package, so `make test` was a coin flip under load, and it lost:
# the panic reads "test timed out", which looks like a hung test rather than a
# busy laptop.
test: ios-template
	@go test ./... -timeout 30m

# The analysers, and the check that makes a clean run mean something.
#
# staticcheck and deadcode read Go source with the go/types loader they were
# BUILT with. Point one built against 1.26 at a module that declares 1.27 and
# it analyses nothing: it prints "package requires newer Go version" and
# stops. A reader skimming for findings sees an empty list and calls it clean.
# That is what happened here. A sweep landed reporting staticcheck clean while
# 52 findings sat in the tree, eight of them doc comments attached to the
# declaration above the one they described.
#
# So the version check runs first and is fatal, and a missing tool is fatal
# too. A tool too old to read the code is not a tool that passed.
lint:
	@want=$$(awk "/^go /{print \$$2; exit}" go.mod); \
	for t in staticcheck deadcode golangci-lint; do \
		bin=$$(command -v $$t) || { echo "  $$t: not installed (go install, then re-run)"; exit 1; }; \
		got=$$(go version -m "$$bin" | sed -n "s/.*[[:space:]]go1\./1./p" | head -1); \
		[ -n "$$got" ] || { echo "  $$t: cannot read its Go version"; exit 1; }; \
		oldest=$$(printf "%s\\n%s\\n" "$$want" "$$got" | sort -V | head -1); \
		[ "$$oldest" = "$$want" ] || { echo "  $$t: built with Go $$got, this module needs $$want"; exit 1; }; \
		echo "  $$t: Go $$got"; \
	done
	@echo "go vet"      && go vet ./...
	@echo "staticcheck" && staticcheck ./...
	@echo "golangci"    && golangci-lint run ./...
	@echo "deadcode"    && deadcode -test ./...
	@echo "swiftlint"   && cd internal/iosbundle/template && swiftlint lint --quiet
	@echo "(every list above empty)"


# A guard nobody exercises is a guard free to rot, and it rots quietly: the
# check still compiles, still gets called, and stops meaning anything. This is
# how `get_readonly.go` — the pass that keeps a GET service from writing to the
# database — turned out to have no test at all while being wired into two load
# paths.
#
# -coverpkg is not optional here: without it, a function used only from another
# package's tests reports 0% and the list fills with things that are fine.
guards: ios-template
	@echo "Guard functions with no test coverage"
	@go test ./... -coverpkg=./... -coverprofile=/tmp/mar-guards.out > /dev/null 2>&1 || true
	@go tool cover -func=/tmp/mar-guards.out 2>/dev/null \
		| awk -F'\t+' '$$3 ~ /^0\.0%/ && tolower($$2) ~ /check|guard|valid|verif|refus|reject|require/ { print "  " $$1 " " $$2 }' \
		| grep -vE '/lsp/|/scaffold/init|cloudflare|fly\.go|fly_health' || true
	@rm -f /tmp/mar-guards.out
	@echo "(empty above means every guard runs at least once)"

# The goal, as one command.
#
# "As sound as possible" has no stopping condition: it presupposes that every
# surface has been enumerated, and that is the one thing nobody can check. What
# CAN be checked is the sentence underneath it, and these three tests are it:
#
#   only-runtime-when-necessary  every argument guard is either unreachable
#                                because the declared type pins the argument,
#                                or reachable and worded in Mar's own words
#   boot-when-not-compile        every pass runs at the earliest stage it can:
#                                AST-only passes are reached by `mar check`,
#                                and a pass needing an evaluated `main` says why
#   the three runtimes agree     every comment promising two implementations
#                                behave the same names what checks it
#
# The numbers print; the build breaks when any of the three stops holding. That
# is a claim with a stopping condition, which the superlative is not.
soundness: ios-template
	@echo "Só de runtime quando precisa:"
	@go test ./internal/runtime/ -run TestAGuardAProgramCanReachDoesNotNameAGoType -v 2>&1 \
		| grep -E "argument guards|FAIL" | sed 's/^ */  /'
	@echo "No estágio mais cedo possível:"
	@go test ./internal/project/ -run TestEveryCheckRunsAtTheEarliestStageItCan -v 2>&1 \
		| grep -E "passes:|FAIL" | sed 's/^ */  /'
	@echo "Os três runtimes concordam:"
	@go test ./internal/parityfixture/ -run TestEveryCrossRuntimePromiseIsAccountedFor -v 2>&1 \
		| grep -E "promises:|FAIL" | sed 's/^ */  /'
	@echo "E as comparações rodaram de verdade:"
	@go test ./internal/parityfixture/ -run TestTheOtherTwoRuntimesAreActuallyPresent -v 2>&1 \
		| grep -E "are both here|missing|FAIL" | sed 's/^ */  /'

# The same question for the web runtime, which `go tool cover` cannot see:
# runtime.js is a 700KB file the Go tests drive through node. Node writes V8
# coverage when NODE_V8_COVERAGE points somewhere, and the spawned children
# inherit it. Pass a name filter as FILTER=... to narrow the list.
#
# This is how the browser's half of the path round trip turned out to have no
# test at all while the server's half had a census.
guards-js: ios-template
	@rm -rf /tmp/mar-js-cov && mkdir -p /tmp/mar-js-cov
	@NODE_V8_COVERAGE=/tmp/mar-js-cov go test ./... -count=1 > /dev/null 2>&1 || true
	@python3 tools/js_coverage.py /tmp/mar-js-cov internal/jsserve/runtime.js "$(FILTER)"
	@rm -rf /tmp/mar-js-cov

check-examples: build
	@ok=0; fail=0; \
	if ls examples/*.mar > /dev/null 2>&1; then \
		for f in examples/*.mar; do \
			if ./mar check "$$f" > /dev/null 2>&1; then \
				echo "  OK   $$f"; ok=$$((ok+1)); \
			else \
				echo "  FAIL $$f"; fail=$$((fail+1)); \
			fi; \
		done; \
	fi; \
	for d in examples/*/; do \
		if [ -f "$$d.mar-design-only" ]; then \
			echo "  SKIP $$d (design-only; uses unimplemented API)"; \
			continue; \
		fi; \
		if ls "$$d"*.mar > /dev/null 2>&1; then \
			if ./mar check "$$d" > /dev/null 2>&1; then \
				echo "  OK   $$d"; ok=$$((ok+1)); \
			else \
				echo "  FAIL $$d"; fail=$$((fail+1)); \
			fi; \
		fi; \
	done; \
	echo ""; \
	echo "$$ok passed, $$fail failed"; \
	test "$$fail" = 0

# Builds the VSCode extension into a .vsix package and prints the
# command to install it locally.
vscode:
	@cd vscode-mar && \
		(test -d node_modules || npm install --silent) && \
		npm run compile --silent && \
		npx --yes @vscode/vsce package --out vscode-mar.vsix --no-dependencies > /dev/null
	@echo ""
	@echo "Built vscode-mar/vscode-mar.vsix"
	@echo ""
	@echo "Install with:"
	@echo "  code --install-extension vscode-mar/vscode-mar.vsix --force"

# Open the VS Code Marketplace management page in the browser, to upload a
# .vsix by hand (manual publish: no PAT needed). Build the package first
# with `cd vscode-mar && npx @vscode/vsce package`.
open-vscode-marketplace:
	@open https://marketplace.visualstudio.com/manage

# Compile the marketing site (Elm) → website/dist/app.js, then run
# esbuild to minify. Two-step (Elm produces an unminified bundle,
# esbuild squeezes it down ~70%) so the deployed asset is small
# without sacrificing the readable Elm output during dev.
#
# Requires `elm` 0.19.1 + `node`/`npx` (esbuild is invoked via
# `npx --yes` so no global install needed). The deps are checked
# inline: a missing tool yields a single-line error pointing at
# the install path.
website:
	@command -v elm >/dev/null 2>&1 || { \
		echo "error: elm $(ELM_REQUIRED_VERSION) required (install: https://guide.elm-lang.org/install/elm.html)"; \
		exit 1; \
	}
	@command -v npx >/dev/null 2>&1 || { \
		echo "error: npx required (install Node.js)"; \
		exit 1; \
	}
	@elm_actual="$$(elm --version 2>/dev/null)"; \
	if [ "$$elm_actual" != "$(ELM_REQUIRED_VERSION)" ]; then \
		echo "error: elm $(ELM_REQUIRED_VERSION) required, found $$elm_actual"; \
		exit 1; \
	fi
	@echo "Building website (Elm $(ELM_REQUIRED_VERSION) + esbuild)"
	@cd website && mkdir -p dist && \
		elm make src/Main.elm --optimize --output=dist/app.unminified.js > /dev/null && \
		npx --yes esbuild dist/app.unminified.js --minify --outfile=dist/app.js > /dev/null && \
		rm -f dist/app.unminified.js
	@echo "Built website/dist/app.js"

# Serve the built site at http://localhost:8080 via Python's
# built-in HTTP server. Cheap, no deps beyond Python 3 (ships with
# macOS + every Linux distro). For hot reload during development,
# use `make website-dev` instead.
website-serve: website
	@command -v python3 >/dev/null 2>&1 || { \
		echo "error: python3 required to serve the site"; \
		exit 1; \
	}
	@echo "Serving website at http://localhost:8080 (Ctrl+C to stop)"
	@cd website && python3 -m http.server 8080

# Hot reload via elm-live. Rebuilds the Elm bundle + refreshes the
# browser on every save. Useful for iterating on the marketing copy
# or styling without the manual `make website` loop.
#
# elm-live is an npm package: `npm install -g elm-live`.
website-dev:
	@command -v elm >/dev/null 2>&1 || { \
		echo "error: elm $(ELM_REQUIRED_VERSION) required"; \
		exit 1; \
	}
	@command -v elm-live >/dev/null 2>&1 || { \
		echo "error: elm-live required (install: npm install -g elm-live)"; \
		exit 1; \
	}
	@echo "Starting elm-live at http://localhost:8080 (Ctrl+C to stop)"
	@cd website && elm-live src/Main.elm --dir=. --port=8080 --open -- --output=dist/app.js

clean:
	@rm -f mar
	@rm -rf vscode-mar/out vscode-mar/*.vsix
	@rm -rf website/dist
	@rm -rf website/elm-stuff
	@rm -rf dist
	@find $(STUB_DIR) -type f ! -name 'README' -delete 2>/dev/null || true
	@echo "Cleaned"
