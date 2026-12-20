PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
SYSTEMD_DIR ?= /etc/systemd/system

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build clean install uninstall screenshots

all: build

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o pvpnd  ./cmd/pvpnd
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o pvpn   ./cmd/pvpn
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o pvpnctl ./cmd/pvpnctl

# Regenerates the README images from the current UI code. Needs chromium (for
# the colour flag emoji in the server grid) and ImageMagick; only ever run by
# hand, never by CI.
screenshots:
	go run ./tools/screenshot -out assets
	./tools/screenshot/compose.sh assets

clean:
	rm -f pvpn pvpnd pvpnctl

# File set mirrors install.sh exactly (binaries + all three systemd
# artifacts). Enabling/starting is left to the user (see README
# "Build from source"); group/directory creation is install.sh's and
# the AUR hook's job, since `make install` is also used by packagers
# with DESTDIR. The SUDO_USER Environment injection this target used
# to do is gone: install.sh migrates legacy home config/session
# itself, and the unit's HOME=/var/lib/pvpn covers the rest.
install: build
	install -Dm755 pvpnd   $(DESTDIR)$(BINDIR)/pvpnd
	install -Dm755 pvpn    $(DESTDIR)$(BINDIR)/pvpn
	install -Dm755 pvpnctl $(DESTDIR)$(BINDIR)/pvpnctl
	sed 's|^ExecStart=.*|ExecStart=$(BINDIR)/pvpnd|' \
		dist/pvpnd.service | install -Dm644 /dev/stdin $(DESTDIR)$(SYSTEMD_DIR)/pvpnd.service
	install -Dm644 dist/pvpn-preboot-killswitch.service $(DESTDIR)$(SYSTEMD_DIR)/pvpn-preboot-killswitch.service
	install -Dm644 dist/systemd-time-wait-sync-pvpn-override.conf $(DESTDIR)$(SYSTEMD_DIR)/systemd-time-wait-sync.service.d/pvpn-override.conf

uninstall:
	-systemctl stop pvpnd 2>/dev/null || true
	-systemctl disable pvpnd pvpn-preboot-killswitch.service 2>/dev/null || true
	rm -f $(DESTDIR)$(BINDIR)/pvpn
	rm -f $(DESTDIR)$(BINDIR)/pvpnd
	rm -f $(DESTDIR)$(BINDIR)/pvpnctl
	rm -f $(DESTDIR)$(SYSTEMD_DIR)/pvpnd.service
	rm -f $(DESTDIR)$(SYSTEMD_DIR)/pvpn-preboot-killswitch.service
	rm -f $(DESTDIR)$(SYSTEMD_DIR)/systemd-time-wait-sync.service.d/pvpn-override.conf
	-rmdir $(DESTDIR)$(SYSTEMD_DIR)/systemd-time-wait-sync.service.d 2>/dev/null || true
	-systemctl daemon-reload 2>/dev/null || true
