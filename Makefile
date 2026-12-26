PREFIX ?= $(HOME)/.local
CODEX_HOME ?= $(HOME)/.codex
CLAUDE_CONFIG_DIR ?= $(HOME)/.claude
PI_CODING_AGENT_DIR ?= $(HOME)/.pi/agent

.PHONY: install cli codex codex-hooks claude pi test

install: cli codex claude pi

cli:
	mkdir -p "$(PREFIX)/bin"
	cd cli && go build -mod=readonly -o "$(abspath $(PREFIX))/bin/botcomm-agent" .

codex:
	mkdir -p "$(CODEX_HOME)/skills/botcomm/agents"
	cp skills/botcomm/SKILL.md "$(CODEX_HOME)/skills/botcomm/"
	cp skills/botcomm/agents/openai.yaml "$(CODEX_HOME)/skills/botcomm/agents/"

codex-hooks: cli codex
	@test "$(PREFIX)" = "$(HOME)/.local" || { echo "Adjust the botcomm-agent path in hooks.json for a custom PREFIX."; exit 1; }
	python3 integrations/install_hooks.py "$(CODEX_HOME)/hooks.json"
	@echo "Review the BotComm hooks with /hooks in Codex."

claude: destination = $(CLAUDE_CONFIG_DIR)
pi: destination = $(PI_CODING_AGENT_DIR)
pi: pi-extension

.PHONY: pi-extension
pi-extension:
	mkdir -p "$(PI_CODING_AGENT_DIR)/extensions"
	cp integrations/pi/botcomm.ts "$(PI_CODING_AGENT_DIR)/extensions/"

claude pi:
	mkdir -p "$(destination)/skills/botcomm"
	awk '{print} NR == 1 {print "disable-model-invocation: true"}' skills/botcomm/SKILL.md > "$(destination)/skills/botcomm/SKILL.md"

test:
	cd cli && go test -mod=readonly -race ./...
	cd cli && go vet -mod=readonly ./...
	@if [ -f ../core/.golangci.yml ]; then cd cli && golangci-lint run --config ../../core/.golangci.yml ./...; fi
