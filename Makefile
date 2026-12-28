.PHONY: all build build-macos-helper build-macos bundle-macos install-macos uninstall-macos clean install test

PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
MACOSX_DEPLOYMENT_TARGET ?= 27.0
MACOS_APP_NAME ?= CalBar.app
MACOS_APP_DIR ?= $(HOME)/Applications
MACOS_LAUNCHAGENT_LABEL ?= com.github.cpuguy83.calbar
MACOS_LAUNCHAGENT_DIR ?= $(HOME)/Library/LaunchAgents
MACOS_LOG_DIR ?= $(HOME)/Library/Logs
MACOS_SIGN_IDENTITY ?= -

all: build

build:
	go build -o calbar ./cmd/calbar

build-macos-helper:
	MACOSX_DEPLOYMENT_TARGET=$(MACOSX_DEPLOYMENT_TARGET) xcrun swiftc -O cmd/calbar-macos-helper/main.swift -o calbar-macos-helper

build-macos: build build-macos-helper

bundle-macos: build-macos
	rm -rf "$(MACOS_APP_NAME)"
	mkdir -p \
		"$(MACOS_APP_NAME)/Contents/MacOS" \
		"$(MACOS_APP_NAME)/Contents/Resources"
	cp configs/macos/Info.plist "$(MACOS_APP_NAME)/Contents/Info.plist"
	plutil -replace LSMinimumSystemVersion -string "$(MACOSX_DEPLOYMENT_TARGET)" "$(MACOS_APP_NAME)/Contents/Info.plist"
	tmpdir="$$(mktemp -d)" && trap 'rm -rf "$$tmpdir"' EXIT && \
		mkdir -p "$$tmpdir/CalBar.iconset" && \
		xcrun swift configs/macos/render-icon.swift configs/macos/AppIcon.svg "$$tmpdir/AppIcon.png" && \
		for size in 16 32 128 256 512; do \
			sips -z $$size $$size "$$tmpdir/AppIcon.png" --out "$$tmpdir/CalBar.iconset/icon_$${size}x$${size}.png" >/dev/null; \
			double=$$((size * 2)); \
			sips -z $$double $$double "$$tmpdir/AppIcon.png" --out "$$tmpdir/CalBar.iconset/icon_$${size}x$${size}@2x.png" >/dev/null; \
		done && \
		iconutil -c icns "$$tmpdir/CalBar.iconset" -o "$(MACOS_APP_NAME)/Contents/Resources/AppIcon.icns"
	cp calbar-macos-helper "$(MACOS_APP_NAME)/Contents/MacOS/CalBar"
	cp calbar "$(MACOS_APP_NAME)/Contents/MacOS/calbar-daemon"
	codesign --force --sign "$(MACOS_SIGN_IDENTITY)" "$(MACOS_APP_NAME)/Contents/MacOS/calbar-daemon"
	codesign --force --sign "$(MACOS_SIGN_IDENTITY)" "$(MACOS_APP_NAME)"

install-macos: bundle-macos
	mkdir -p "$(MACOS_APP_DIR)" "$(MACOS_LAUNCHAGENT_DIR)" "$(MACOS_LOG_DIR)"
	rm -rf "$(MACOS_APP_DIR)/$(MACOS_APP_NAME)"
	cp -R "$(MACOS_APP_NAME)" "$(MACOS_APP_DIR)/$(MACOS_APP_NAME)"
	/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$(MACOS_APP_DIR)/$(MACOS_APP_NAME)"
	sed \
		-e 's|__APP_PATH__|$(MACOS_APP_DIR)/$(MACOS_APP_NAME)|g' \
		-e 's|__LOG_DIR__|$(MACOS_LOG_DIR)|g' \
		configs/macos/$(MACOS_LAUNCHAGENT_LABEL).plist > "$(MACOS_LAUNCHAGENT_DIR)/$(MACOS_LAUNCHAGENT_LABEL).plist"
	-launchctl bootout "gui/$$(id -u)/$(MACOS_LAUNCHAGENT_LABEL)" 2>/dev/null
	launchctl bootstrap "gui/$$(id -u)" "$(MACOS_LAUNCHAGENT_DIR)/$(MACOS_LAUNCHAGENT_LABEL).plist"
	@echo "Installed $(MACOS_APP_DIR)/$(MACOS_APP_NAME)"
	@echo "Loaded LaunchAgent $(MACOS_LAUNCHAGENT_DIR)/$(MACOS_LAUNCHAGENT_LABEL).plist"
	@echo "Logs: $(MACOS_LOG_DIR)/calbar.log"

uninstall-macos:
	-launchctl bootout "gui/$$(id -u)/$(MACOS_LAUNCHAGENT_LABEL)" 2>/dev/null
	rm -f "$(MACOS_LAUNCHAGENT_DIR)/$(MACOS_LAUNCHAGENT_LABEL).plist"
	rm -rf "$(MACOS_APP_DIR)/$(MACOS_APP_NAME)"

clean:
	rm -rf calbar calbar-macos-helper "$(MACOS_APP_NAME)"

install: build
	install -Dm755 calbar $(DESTDIR)$(BINDIR)/calbar
	install -Dm644 configs/calbar.service $(DESTDIR)$(PREFIX)/lib/systemd/user/calbar.service

install-user: build
	mkdir -p ~/.local/bin
	cp calbar ~/.local/bin/
	mkdir -p ~/.config/systemd/user
	cp configs/calbar.service ~/.config/systemd/user/
	@echo "Installed to ~/.local/bin"
	@echo "Run: systemctl --user enable --now calbar"

uninstall:
	rm -f $(DESTDIR)$(BINDIR)/calbar
	rm -f $(DESTDIR)$(PREFIX)/lib/systemd/user/calbar.service

test:
	go test ./...

fmt:
	go fmt ./...

lint:
	go vet ./...
