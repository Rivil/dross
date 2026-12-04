.PHONY: build install uninstall clean test tidy doctor release-snapshot evals evals-red evals-judge

BIN_DIR     ?= $(HOME)/.local/bin
SKILLS_DIR  ?= $(HOME)/.claude/skills
PROMPTS_DIR ?= $(HOME)/.claude/dross/prompts

# Build metadata injected into internal/cmd version vars. Version stays at
# whatever the source default is for dev builds; releases override all three
# from goreleaser.
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X github.com/Rivil/dross/internal/cmd.Commit=$(COMMIT) \
           -X github.com/Rivil/dross/internal/cmd.Date=$(DATE)

build:
	go build -ldflags "$(LDFLAGS)" -o dross ./cmd/dross

# Local snapshot via goreleaser — does not push or tag, just produces dist/.
release-snapshot:
	goreleaser release --snapshot --clean

tidy:
	go mod tidy

test:
	go test -count=1 ./...

# Prompt-behaviour evals: run the cases under evals/ against this tree's prompts
# and a dross built from it, with `claude plugin eval`. On demand and paid (a
# real claude session per run), so never part of `make test` or CI. evals-red
# proves each case fails against its own evals/<case>/regress.patch. Cost
# ceiling per claude invocation: DROSS_EVALS_MAX_COST_USD (see scripts/evals.sh).
# evals-judge runs the judge-graded cases (a grader with type: llm), which
# make evals leaves out. CASE=<glob> keeps only the matching cases; it reaches
# the script as its --case argument, never as an env var the script reads.
evals:
	@bash scripts/evals.sh$(if $(CASE), --case '$(CASE)')

evals-red:
	@bash scripts/evals.sh --red$(if $(CASE), --case '$(CASE)')

evals-judge:
	@bash scripts/evals.sh --judge$(if $(CASE), --case '$(CASE)')

# Dev install: `dross install` is the single installer. make install builds,
# drops the binary on PATH, then delegates the skills/prompts sync to the freshly
# built binary in --link mode — symlinking assets/ so edits apply immediately.
# The binary installs into $HOME/.claude (skills) and $HOME/.claude/dross/prompts.
# The binary is swapped in by RENAME, never copied over the live file. A
# copy-over rewrites the inode a running dross may be executing — on macOS that
# SIGKILLs every later invocation of it (exit 137, no output) until the file is
# removed — and the rm-first workaround leaves a window with no binary at all,
# which a long-running caller loop observed as FileNotFoundError mid-install
# (2026-09-19). mv is atomic: callers keep the old inode until they exit.
# install.sh has always done it this way; this matches it.
install: build
	@mkdir -p $(BIN_DIR)
	@cp dross $(BIN_DIR)/.dross.tmp.$$$$ && mv -f $(BIN_DIR)/.dross.tmp.$$$$ $(BIN_DIR)/dross
	@echo "binary  → $(BIN_DIR)/dross"
	@./dross install --link
	@echo ""
	@echo "Done. If $(BIN_DIR) isn't in PATH, add to your shell rc:"
	@echo "  export PATH=\"$(BIN_DIR):\$$PATH\""
	@echo ""
	@echo "Then in any Claude Code session:"
	@echo "  /dross-init     greenfield bootstrap"
	@echo "  /dross-onboard  adopt existing repo"

uninstall:
	@if [ -z "$(SKILLS_DIR)" ]; then echo "refusing — SKILLS_DIR is empty"; exit 1; fi
	rm -f $(BIN_DIR)/dross
	@for d in $(SKILLS_DIR)/dross-*; do \
		[ -d "$$d" ] && rm -rf "$$d" && echo "removed $$d"; \
	done
	rm -f $(PROMPTS_DIR)
	@echo "Uninstalled. If $(PROMPTS_DIR)'s parent (~/.claude/dross) is empty you may want to remove it manually."

# Sanity-check the install. Detects: stale binary (sources newer than the
# installed binary), PATH dross resolving somewhere other than $(BIN_DIR),
# slash commands not symlinked or pointing into a different checkout, and
# missing prompts. Exits non-zero on any issue so CI can use it.
doctor:
	@issues=0; \
	echo "Checking dross install..."; \
	echo ""; \
	echo "Binary:"; \
	if command -v dross >/dev/null 2>&1; then \
		path_bin=$$(command -v dross); \
		echo "  ✓ on PATH at $$path_bin"; \
		if [ "$$path_bin" != "$(BIN_DIR)/dross" ]; then \
			echo "  ⚠ \$$(which dross) differs from \$$(BIN_DIR)/dross ($(BIN_DIR)/dross)"; \
			echo "    'make install' writes to $(BIN_DIR) — your PATH dross will not be updated"; \
			issues=$$((issues+1)); \
		fi; \
	else \
		echo "  ✗ not on PATH"; \
		issues=$$((issues+1)); \
		if [ -x "$(BIN_DIR)/dross" ]; then \
			echo "    binary exists at $(BIN_DIR)/dross — add to PATH:"; \
			echo "      export PATH=\"$(BIN_DIR):\$$PATH\""; \
		fi; \
	fi; \
	if [ -x "$(BIN_DIR)/dross" ]; then \
		newer=$$(find $(CURDIR)/cmd $(CURDIR)/internal -name '*.go' -newer $(BIN_DIR)/dross 2>/dev/null | wc -l | tr -d ' '); \
		if [ "$$newer" -gt 0 ]; then \
			echo "  ⚠ $$newer .go file(s) newer than $(BIN_DIR)/dross — run 'make install' to rebuild"; \
			issues=$$((issues+1)); \
		fi; \
	fi; \
	echo ""; \
	echo "Slash commands:"; \
	cmd_total=0; cmd_ok=0; \
	for cmd in $(CURDIR)/assets/commands/dross-*.md; do \
		cmd_total=$$((cmd_total+1)); \
		name=$$(basename $$cmd .md); \
		skill_md=$(SKILLS_DIR)/$$name/SKILL.md; \
		if [ ! -e "$$skill_md" ] && [ ! -L "$$skill_md" ]; then \
			echo "  ✗ /$$name missing — expected $$skill_md"; \
			issues=$$((issues+1)); \
		elif [ -L "$$skill_md" ]; then \
			target=$$(readlink "$$skill_md"); \
			if [ "$$target" = "$$cmd" ]; then \
				cmd_ok=$$((cmd_ok+1)); \
			else \
				echo "  ⚠ /$$name → $$target"; \
				echo "    expected      $$cmd (different checkout?)"; \
				issues=$$((issues+1)); \
			fi; \
		else \
			echo "  ⚠ /$$name is a regular file, not a symlink — re-run 'make install'"; \
			issues=$$((issues+1)); \
		fi; \
	done; \
	echo "  $$cmd_ok/$$cmd_total slash commands correctly linked"; \
	echo ""; \
	echo "Prompts:"; \
	p_total=0; p_ok=0; \
	for p in $(CURDIR)/assets/prompts/*.md; do \
		p_total=$$((p_total+1)); \
		name=$$(basename $$p); \
		target=$(PROMPTS_DIR)/$$name; \
		if [ -e "$$target" ] || [ -L "$$target" ]; then \
			p_ok=$$((p_ok+1)); \
		else \
			echo "  ✗ prompt $$name missing at $$target"; \
			issues=$$((issues+1)); \
		fi; \
	done; \
	echo "  $$p_ok/$$p_total prompts present"; \
	echo ""; \
	if [ $$issues -eq 0 ]; then \
		echo "All checks passed."; \
	else \
		echo "$$issues issue(s) found."; \
		exit 1; \
	fi

clean:
	rm -f dross
	rm -rf dist/
