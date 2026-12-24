# Loop

A lightweight coding agent for your terminal. Ask it to explore a project, fix bugs, edit files, or run commands. Built for local models, including llama.cpp and strata, as well as OpenAI-compatible, Anthropic, and Gemini endpoints.

## Install

Install with Go 1.26.1 or newer:

```sh
go install github.com/gni/loop@latest
```

Or build from source:

```sh
make build
```

## Get started

Start Loop with your model server running:

```sh
loop --endpoint http://localhost:8080/v1 --model local-model
```

Then describe what you want done, or pass a task directly:

```sh
loop "find and fix the failing tests"
```

Use `/config` to change settings. Configuration is saved in `~/.loop/config.json`.

## Everyday use

- **Enter** sends your message.
- **Shift+Enter**, **Alt+Enter**, **Ctrl+J**, or **Ctrl+N** inserts a new line.
- Paste multiple lines without sending them.
- Scroll with the mouse wheel or **PageUp / PageDown**.
- **Ctrl+C** stops the current task.
- Messages sent during a task are queued. **Ctrl+Z** removes the newest waiting message.

## Conversations & file backups

Conversations save automatically once they have content. Empty drafts are not saved.

- `/resume` - choose a conversation with **↑/↓**, then press **Enter** to load it.
- `/new` - start a fresh conversation.
- `/clear` - clear the current conversation.
- `/undo` - revert the last conversational turn.
- `/rollback` - step through per-turn backups of native `write`/`edit` changes (`list`, `status`, `redo`, `to <#id|latest>`).
- `/plan` - view task progress.

To reopen your latest conversation when starting Loop:

```sh
loop --resume
```

## Useful commands

| Command | What it does |
| --- | --- |
| `/help` | Show available commands and hotkeys |
| `/config` | Change settings |
| `/theme` | Switch UI color themes |
| `/model` | Choose or discover a model |
| `/price` | Configure per-model token pricing and currency |
| `/tools` | Enable or disable tools |
| `/agent` | Configure subagent profiles and orchestration |
| `/subagents` | Inspect live and recent subagent runs |
| `/skills` | View or load skills |
| `/changes` | Inspect Git status and diffs |
| `/rollback` | Switch between per-turn file backups |
| `/doctor` | Check environment, provider, and tools |
| `/nostop` | Choose a work mode and pause interval |
| `/exit` | Quit |

Loop can read and edit files, search code, delegate to subagents, and run background commands. Skills, MCP servers, plugins, and custom slash commands let you extend it.

Loop runs commands on your machine. Review approvals and use source control; use an isolated environment for untrusted work. `--yes` skips approval prompts.

[MIT license](LICENSE) · Lucian BLETAN
