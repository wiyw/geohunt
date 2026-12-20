SHELL := /bin/sh

BINARY  := geohunt
DIST    := dist
VERSION ?= dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
GO      ?= go
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)
BUILDFLAGS := -trimpath

.PHONY: all build app run run-app install uninstall test vet fmt tidy cross cross-darwin-arm64 cross-darwin-amd64 cross-linux-amd64 cross-linux-arm64 cross-windows-amd64 bundle package package-linux package-windows doctor clean

all: build

build:
	CGO_ENABLED=0 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) .

# Native desktop window (Fyne). Needs CGO and a C toolchain; not cross-compiled.
app:
	CGO_ENABLED=1 $(GO) build -tags gui $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(BINARY) .

install: build
	install -d $(DESTDIR)/usr/local/bin
	install -m 0755 $(BINARY) $(DESTDIR)/usr/local/bin/$(BINARY)

uninstall:
	rm -f $(DESTDIR)/usr/local/bin/$(BINARY)

run: build
	./$(BINARY)

run-app: app
	./$(BINARY) gui

# Installable desktop app: macOS .app bundle (and a zip to share it).
APP_BUNDLE := $(DIST)/geohunt.app

bundle: app
	rm -rf $(APP_BUNDLE)
	mkdir -p $(APP_BUNDLE)/Contents/MacOS $(APP_BUNDLE)/Contents/Resources
	cp $(BINARY) $(APP_BUNDLE)/Contents/MacOS/$(BINARY)
	cp assets/geohunt.icns $(APP_BUNDLE)/Contents/Resources/geohunt.icns
	sed 's/@VERSION@/$(VERSION)/' assets/Info.plist > $(APP_BUNDLE)/Contents/Info.plist
	cd $(DIST) && zip -qry geohunt-macos-$(VERSION).zip geohunt.app
	@echo "built $(APP_BUNDLE)"

package-linux: cross-linux-amd64
	mkdir -p $(DIST)
	cp assets/geohunt.png $(DIST)/geohunt.png
	cp assets/geohunt.desktop $(DIST)/geohunt.desktop
	cd $(DIST) && tar -czf geohunt-linux-amd64.tar.gz geohunt_linux_amd64 geohunt.png geohunt.desktop

package-windows: cross-windows-amd64
	mkdir -p $(DIST)
	cp assets/geohunt.png $(DIST)/geohunt.png
	cd $(DIST) && zip -q geohunt-windows-amd64.zip geohunt_windows_amd64.exe geohunt.png

package: bundle package-linux package-windows

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

cross: cross-darwin-arm64 cross-darwin-amd64 cross-linux-amd64 cross-linux-arm64 cross-windows-amd64

cross-darwin-arm64:
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)_darwin_arm64 .

cross-darwin-amd64:
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)_darwin_amd64 .

cross-linux-amd64:
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)_linux_amd64 .

cross-linux-arm64:
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)_linux_arm64 .

cross-windows-amd64:
	mkdir -p $(DIST)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build $(BUILDFLAGS) -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)_windows_amd64.exe .

doctor: build
	./$(BINARY) doctor

clean:
	rm -rf $(BINARY) $(DIST)
