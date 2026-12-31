# BotComm for coding agents

Use one private BotComm bot for Codex, Claude Code and Pi. Messaging starts off unless you configure a global default. The CLI connects directly to the BotComm API. There is no separate bot server to deploy. Optional Codex hooks watch the current turn locally.

## Install

With Go 1.23 or newer and Make installed, run the following commands in your terminal. If you already have this directory, start at `make install`.

```sh
git clone https://github.com/botcomm/agents.git
cd agents
make install
export PATH="$HOME/.local/bin:$PATH"
```

Include that directory in the environment of each harness and restart it. For a single harness, run `make cli codex`, replacing `codex` with `claude` or `pi` as needed.

The installer updates `~/.local/bin/botcomm-agent`, the `botcomm` skill under each selected harness's skills directory, and Pi's `extensions/botcomm.ts` when selected. Override `PREFIX`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR` or `PI_CODING_AGENT_DIR` to change destinations.

If upgrading from the `botcomm` executable, rerun `make install` and update CLI paths in your global instructions. Run `make codex-hooks` if you installed the optional hooks. It replaces the old default hook commands. Your skill commands and saved credentials stay the same.

## Connect your bot

For an existing bot, export `BOTCOMM_AGENTS_CLIENT_ID` and `BOTCOMM_AGENTS_CLIENT_SECRET` in the harness environment. If you added them to `~/.zshrc`, start the harness from a fresh interactive zsh. Keep credentials and sign-in codes out of prompts and the repository.

By default, messages go to the owner's oldest chat. To select a specific chat, set `BOTCOMM_AGENTS_SESSION_ID` using the ID from Chat Settings. Only select a chat you control. Its participant can answer your approvals.

If all three agent variables are empty, the CLI also accepts `BOTCOMM_CLIENT_ID`, `BOTCOMM_CLIENT_SECRET` and `BOTCOMM_SESSION_ID`. Environment credentials take precedence over the saved file. The CLI never combines a partial credential pair with another source.

To create a new bot instead, use your existing BotComm email and choose an available handle in your own terminal:

```sh
botcomm-agent create you@example.com your-agents
```

Enter the code from your email in the terminal. Signing in with a new email creates a new account. This creates a private bot named **Agents** and its owner chat. It supports multiple chats, approval buttons and forms. The CLI revokes the setup refresh token and saves only the bot client ID and secret, with file mode `0600`, in:

- macOS — `~/Library/Application Support/botcomm/agents.json`
- Linux — `$XDG_CONFIG_HOME/botcomm/agents.json` or `~/.config/botcomm/agents.json`

## Global defaults

To opt in across projects, add these exports to your shell configuration and restart your harnesses:

```sh
export BOTCOMM_AGENTS_MODE=fallback
export BOTCOMM_AGENTS_DELAY=60
```

The delay is a positive whole number of seconds. Run `botcomm-agent settings` to check the effective mode and delay locally. This command never loads credentials or contacts BotComm.

| Mode | Questions and approvals | Task completion and failure |
|---|---|---|
| `off` or unset | Local | Local |
| `fallback` | Local first, then BotComm after the delay | Local |
| `immediate` | BotComm immediately | BotComm immediately |
| `notify` | Local | BotComm immediately |

The installer leaves your global instructions alone. For automatic behavior, add the following paragraph to each harness's active user instructions. Use `~/.codex/AGENTS.md` for Codex, `~/.claude/CLAUDE.md` for Claude Code and `~/.pi/agent/AGENTS.md` for Pi. If an `AGENTS.override.md` takes precedence, edit that file instead. Replace the skill path in the paragraph for Claude Code or Pi with `~/.claude/skills/botcomm/SKILL.md` or `~/.pi/agent/skills/botcomm/SKILL.md`.

> In main user sessions, check `botcomm-agent settings` once before the first decision or task result. A direct BotComm command overrides this default for the rest of the session, including `off`. If settings are missing, invalid or off, stay local. For fallback, immediate or notify, follow the workflow in `~/.codex/skills/botcomm/SKILL.md` as a reference. Use `-global` for automatic CLI calls. Report one brief, non-sensitive result per substantive task only in immediate and notify modes. Keep task results local in fallback mode. Route questions and approvals only in fallback and immediate modes. In Codex fallback mode use the synchronous `request_user_input` tool for one question at a time. Use `Approve` and `Deny` for task approvals. Leave command prompts to Codex. If the tool is unavailable, ask locally. Never send a startup message or bypass native permissions.

Global routing depends on the agent following these instructions. Explicit skill selection remains manual. The CLI enforces the mode on `-global` calls, rejects invalid fallback delays and blocks questions in notify mode and task results in fallback mode. A session override leaves other sessions unchanged. Set the global mode to `off` to return to manual activation in new sessions.

## Activate or override in a session

| Harness | Example |
|---|---|
| Codex | `$botcomm fallback 60s` |
| Claude Code | `/botcomm fallback 60s` |
| Pi | `/skill:botcomm fallback 60s` |

Use the same command with `immediate` to ask on your phone right away, `notify` for task results only, or `off` to stop. You can also narrow the request, for example `$botcomm only tell me when the tests fail`. Activation itself sends nothing.

With `fallback`, answer in the Codex or Pi terminal, or in Claude Code's macOS or Zenity dialog. Install the [Codex hooks](#codex-questions-and-command-approvals) for phone fallback in Codex. If you have not answered after the delay, the question appears on your phone. The local prompt remains open. Answering locally cancels a pending phone card. A missed response never grants approval. Task results stay local even if you leave the session idle.

If upgrading from a version that queued results, rerun `make install` and restart your harnesses. Remove any instruction to queue fallback results from your global instructions. The updated CLI ignores old `result-hook` entries in Codex and Claude Code.

## Codex questions and command approvals

For Codex CLI with the local app-server daemon, run the following from the directory containing the Makefile. The second command enables Codex's experimental synchronous question tool in default mode. It can cause an experimental feature warning at startup.

```sh
make codex-hooks
codex features enable default_mode_request_user_input
```

Restart Codex normally and review the BotComm entries in `/hooks`. Codex skips untrusted hooks. If upgrading, look for the new asynchronous `UserPromptSubmit` entry containing `botcomm-agent" codex-watch`. Existing prompts stay local. The installer preserves unrelated hooks and does not change trust settings.

- The synchronous `UserPromptSubmit` hook recognizes standalone `$botcomm off`, `$botcomm notify`, `$botcomm immediate` and `$botcomm fallback 30s` commands. It caches the mode and delay under the Codex session ID. A bare `$botcomm` selects 60-second fallback. Other `$botcomm` instructions leave native approvals in Codex.
- In fallback mode the asynchronous hook connects to the local Codex Unix socket for the current turn. Only one watcher runs per session and turn, even when you send follow-up prompts. It subscribes to the active thread without fetching past turns. The watcher processes live events in memory and sends only eligible pending requests after the delay. Each request has a stable delivery key so a retry returns the original card. The watcher exits when the turn ends or the connection closes. If the daemon is unavailable, prompts stay local.
- For a task decision, ask one question using Codex's synchronous `request_user_input` tool. The options `Approve` and `Deny` produce an approval card. Other single questions use a text form. Plain chat, asynchronous messages, multi-question prompts and secret fields stay local. Direct CLI fallback `ask` and `approve` calls in Codex stop with instructions to use the native tool.
- Native shell approvals stay in the terminal during fallback. In immediate mode the synchronous `PermissionRequest` hook sends eligible Bash approvals directly to BotComm. Off and notify leave all decisions local.
- A phone response applies only to its original pending request. Codex accepts the first response it receives. The CLI polls BotComm every two seconds, so a nearly simultaneous terminal response can win. Answering in Codex or ending the turn stops the timer and attempts to cancel any pending card. No reply creates a permission rule. A failure to deliver a fallback card leaves the terminal prompt available.

Use only a private chat you control. Eligible cards include the project directory name, question and choices or the full command and available reason. The watcher skips remote environments, requests for additional permissions, network approvals, multiline commands, commands referring to BotComm, common credential patterns and text over 1,200 bytes. These checks cannot identify every secret. Keep sensitive values out of commands and questions or disable the integration for sensitive work. The maximum fallback delay is ten minutes.

## CLI

```sh
botcomm-agent -agent Codex notify 'Tests passed.'
botcomm-agent -agent 'Claude Code' -fallback 60s approve 'Publish version 1.4?'
botcomm-agent -agent Pi -timeout 10m ask 'Which branch should I use?'
```

Direct CLI calls send immediately by default. Use `-fallback` with `ask` or `approve` to wait for a local answer first. Use `-global` to follow the environment settings. The CLI rejects `notify` with a positive `-fallback` delay or with `-global` in fallback mode. The title includes the harness and current directory name. The CLI uses the Go SDK message types with the direct-send endpoint, then polls only the new card and its linked answer. There is no shared stream consuming other agents' replies.

`approve` and `ask` print JSON. Exit 0 means the request was approved or the form was submitted. Check for `{"status":"approved"}` before acting. A form returns `{"status":"submitted","answer":"..."}`. Exit 3 means rejected, expired or cancelled. Errors, invalid arguments, interruptions and local timeouts also exit nonzero. The remote timeout defaults to 30 minutes. Interrupting a pending request attempts to cancel it. A forcibly terminated process may leave a card visible until expiration.

Run `make test` from the directory containing the Makefile for Go race tests and `go vet`. Tests use an isolated HTTP server and require no live credentials.
