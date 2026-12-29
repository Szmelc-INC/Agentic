VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/Szmelc-INC/Agentic/internal/cli.Version=$(VERSION)
BUDGET_LDFLAGS := -s -w -X github.com/Szmelc-INC/Agentic/internal/budget/cli.Version=$(VERSION)
AGENTIC_LDFLAGS := -s -w -X github.com/Szmelc-INC/Agentic/internal/agentic/cli.Version=$(VERSION)
CENTRALA_LDFLAGS := -s -w -X github.com/Szmelc-INC/Agentic/internal/centrala/cli.Version=$(VERSION)
TTS_LDFLAGS := -s -w -X github.com/Szmelc-INC/Agentic/internal/tts/cli.Version=$(VERSION)
PREFIX  ?= /usr/local
# systemd --user does not search $(HOME)/.local/lib/systemd/user: home prefixes get the config dir.
ifeq ($(patsubst $(HOME)/%,home,$(PREFIX)),home)
UNITDIR ?= $(or $(XDG_CONFIG_HOME),$(HOME)/.config)/systemd/user
else
UNITDIR ?= $(PREFIX)/lib/systemd/user
endif

APPDIR  = $(DESTDIR)$(PREFIX)/share/applications
ICONDIR = $(DESTDIR)$(PREFIX)/share/icons/hicolor
# DESKTOP=1 makes `make install` also put shortcuts on the desktop.
DESKTOP ?=

.PHONY: build test vet cross fmt completions install desktop-shortcut clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/ctp ./cmd/ctp
	go build -trimpath -ldflags '$(BUDGET_LDFLAGS)' -o bin/claude-budget ./cmd/claude-budget
	go build -trimpath -ldflags '$(AGENTIC_LDFLAGS)' -o bin/agentic ./cmd/agentic
	go build -trimpath -ldflags '$(CENTRALA_LDFLAGS)' -o bin/centrala ./cmd/centrala
	go build -trimpath -ldflags '$(TTS_LDFLAGS)' -o bin/tts ./cmd/tts

test: vet
	go test ./...
	python3 -I harnesses/claude-code/statusbar/statusbar.py --self-test
	python3 -I -c "import ast,sys; ast.parse(open(sys.argv[1]).read())" harnesses/claude-code/budget-hook/budget_hook.py
	python3 -I internal/tts/worker.py --self-test

vet:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt needed" && exit 1)
	go vet ./...

# One target per system (and one 32-bit) of a release, which skips what does not build with only a warning.
CROSS ?= linux/arm64 linux/386 darwin/arm64 freebsd/amd64 windows/amd64
cross:
	@for t in $(CROSS); do \
		echo "$$t"; CGO_ENABLED=0 GOOS=$${t%/*} GOARCH=$${t#*/} go build -o /dev/null ./cmd/... || exit 1; \
	done

fmt:
	gofmt -w .

completions: build
	mkdir -p completions
	./bin/ctp completion zsh  > completions/_ctp
	./bin/ctp completion bash > completions/ctp.bash
	./bin/ctp completion fish > completions/ctp.fish
	./bin/claude-budget completion zsh  > completions/_claude-budget
	./bin/claude-budget completion bash > completions/claude-budget.bash
	./bin/claude-budget completion fish > completions/claude-budget.fish
	./bin/agentic completion zsh  > completions/_agentic
	./bin/agentic completion bash > completions/agentic.bash
	./bin/agentic completion fish > completions/agentic.fish
	./bin/centrala completion zsh  > completions/_centrala
	./bin/centrala completion bash > completions/centrala.bash
	./bin/centrala completion fish > completions/centrala.fish
	./bin/tts completion zsh  > completions/_tts
	./bin/tts completion bash > completions/tts.bash
	./bin/tts completion fish > completions/tts.fish

install: build completions
	install -Dm755 bin/ctp $(DESTDIR)$(PREFIX)/bin/ctp
	install -Dm755 harnesses/claude-code/statusbar/statusbar.py $(DESTDIR)$(PREFIX)/bin/statusbar-10k
	install -Dm644 completions/_ctp $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_ctp
	install -Dm644 completions/ctp.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/ctp
	install -Dm644 completions/ctp.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/ctp.fish
	install -Dm755 bin/claude-budget $(DESTDIR)$(PREFIX)/bin/claude-budget
	install -Dm644 completions/_claude-budget $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_claude-budget
	install -Dm644 completions/claude-budget.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/claude-budget
	install -Dm644 completions/claude-budget.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/claude-budget.fish
	install -Dm755 bin/agentic $(DESTDIR)$(PREFIX)/bin/agentic
	install -Dm644 completions/_agentic $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_agentic
	install -Dm644 completions/agentic.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/agentic
	install -Dm644 completions/agentic.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/agentic.fish
	install -Dm755 bin/centrala $(DESTDIR)$(PREFIX)/bin/centrala
	ln -sf centrala $(DESTDIR)$(PREFIX)/bin/hq
	install -Dm644 completions/_centrala $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_centrala
	install -Dm644 completions/centrala.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/centrala
	ln -sf centrala $(DESTDIR)$(PREFIX)/share/bash-completion/completions/hq
	install -Dm644 completions/centrala.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/centrala.fish
	install -Dm755 bin/tts $(DESTDIR)$(PREFIX)/bin/tts
	install -Dm644 completions/_tts $(DESTDIR)$(PREFIX)/share/zsh/site-functions/_tts
	install -Dm644 completions/tts.bash $(DESTDIR)$(PREFIX)/share/bash-completion/completions/tts
	install -Dm644 completions/tts.fish $(DESTDIR)$(PREFIX)/share/fish/vendor_completions.d/tts.fish
	install -Dm644 packaging/systemd/agentic-backup.timer $(DESTDIR)$(UNITDIR)/agentic-backup.timer
	install -Dm644 harnesses/claude-code/budget-hook/budget_hook.py $(DESTDIR)$(PREFIX)/lib/claude-budget/budget_hook.py
	install -Dm644 packaging/systemd/claude-budget-watch.timer $(DESTDIR)$(UNITDIR)/claude-budget-watch.timer
	mkdir -p $(DESTDIR)$(UNITDIR)
	sed 's|%h/.local/bin/claude-budget|$(PREFIX)/bin/claude-budget|' packaging/systemd/claude-budget-watch.service \
		> $(DESTDIR)$(UNITDIR)/claude-budget-watch.service
	sed 's|/usr/bin/agentic|$(PREFIX)/bin/agentic|' packaging/systemd/agentic-backup.service \
		> $(DESTDIR)$(UNITDIR)/agentic-backup.service
	install -Dm644 packaging/systemd/agentic-autopilot.timer $(DESTDIR)$(UNITDIR)/agentic-autopilot.timer
	sed 's|/usr/bin/agentic|$(PREFIX)/bin/agentic|' packaging/systemd/agentic-autopilot.service \
		> $(DESTDIR)$(UNITDIR)/agentic-autopilot.service
	sed 's|/usr/bin/agentic|$(PREFIX)/bin/agentic|' packaging/systemd/agentic-gpu-gate.service \
		> $(DESTDIR)$(UNITDIR)/agentic-gpu-gate.service
	sed 's|/usr/bin/tts|$(PREFIX)/bin/tts|' packaging/systemd/tts.service > $(DESTDIR)$(UNITDIR)/tts.service
	mkdir -p $(DESTDIR)$(PREFIX)/share/agentic-101
	cp -r harnesses/claude-code/plugins $(DESTDIR)$(PREFIX)/share/agentic-101/
	install -d "$(APPDIR)"
	@# Full path of the program: the PATH of a desktop session often lacks ~/.local/bin.
	for a in agentic centrala tts; do \
		sed -E "/^(Try)?Exec=/s,(=|\")$$a( |$$),\1$(PREFIX)/bin/$$a\2," packaging/desktop/szmelc-$$a.desktop > "$(APPDIR)/szmelc-$$a.desktop" || exit 1; \
		install -Dm644 packaging/desktop/$$a.svg "$(ICONDIR)/scalable/apps/$$a.svg" || exit 1; \
		for s in 256 128 64 32; do install -Dm644 packaging/desktop/$$a-$$s.png "$(ICONDIR)/$${s}x$$s/apps/$$a.png" || exit 1; done; \
	done
	@if [ "$(DESKTOP)" = 1 ]; then $(MAKE) --no-print-directory desktop-shortcut; fi

# Copies the installed launchers to the desktop (also those of the Arch package).
desktop-shortcut:
	@dir=$$(xdg-user-dir DESKTOP 2>/dev/null); dir=$${dir:-$$HOME/Desktop}; \
	for a in agentic centrala tts; do \
		src=; for d in "$(APPDIR)" "$$HOME/.local/share/applications" /usr/share/applications; do \
			[ -f "$$d/szmelc-$$a.desktop" ] && src="$$d/szmelc-$$a.desktop" && break; done; \
		[ -n "$$src" ] || { echo "no launcher installed yet: run make install first" >&2; exit 1; }; \
		install -Dm755 "$$src" "$$dir/szmelc-$$a.desktop" && echo "shortcut: $$dir/szmelc-$$a.desktop" || exit 1; \
	done

clean:
	rm -rf bin completions
