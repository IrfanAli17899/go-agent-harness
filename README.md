# go-agent-harness

A small AI agent harness in Go, built from scratch to see what happens under the hood of tools like Claude Code. No SDK, no framework: plain HTTP calls to the model, about 4,000 lines of Go written to be read.

> ⚠ **Not sandboxed.** Every edit and shell command waits for your approval, but commands run as you, with your permissions. `-dir` limits the file tools, not `bash`. Run it in a throwaway folder or a container. Sandboxing is next.

<!-- demo GIF / video here -->

## The words, in plain terms

- **Model**: text in, text out. It can't touch your computer and remembers nothing between calls.
- **Tools**: actions your code offers the model, like "read a file" or "run a command". The model asks; your code decides and runs it.
- **Agent**: a model in a loop with tools, choosing its next step until the task is done.
- **Harness**: everything around the model that makes that loop work: the loop itself, the tools, the memory, the safety checks. This repo.
- **MCP**: a standard way to plug outside tools (search, GitHub, databases) into an agent, configured in a file instead of written as code.

## What it does

- Reads, writes and edits files, and runs shell commands, including long ones in the background, like a dev server
- Shows a preview of every edit and command, with red warnings on risky ones, and waits for `y` (`v` shows the parts a preview left out)
- Connects to any MCP server, local (stdio) or remote (HTTP)
- Works with Claude, or a local model through LM Studio or Ollama, and switches models mid-conversation
- Summarizes older turns so long sessions stay within a token budget

## Quick start

Needs Go 1.26+ and an Anthropic API key (or a local model, below).

```bash
git clone https://github.com/IrfanAli17899/go-agent-harness
cd go-agent-harness
make install   # builds ./cmd/cli as `harness` into $(go env GOPATH)/bin
```

Make sure `$(go env GOPATH)/bin` is on your `PATH`. Then, from any folder:

```bash
export ANTHROPIC_API_KEY=...   # better: load it from a file in a subshell, so it never lands in your shell history
cd /path/to/a/throwaway/project
harness
```

It works on the folder you run it from (or `-dir`). Don't run it in your home folder: `bash` can reach anything you can.

Then type a task, for example `the tests fail, find out why and fix them`.

### Local models

Any server that speaks the Anthropic Messages format works. LM Studio and Ollama both do:

```bash
ANTHROPIC_BASE_URL=http://localhost:1234 harness -model qwen3-4b-instruct-2507-mlx
```

Small local models are a good way to see agents fail: invalid tool calls, claimed work that never happened. Haiku 5.5 is the default model.

### Flags

| Flag | Default | What it does |
|---|---|---|
| `-dir` | `.` | Project root for the file tools. Not a sandbox for `bash` |
| `-model` | provider default | Model name |
| `-provider` | `anthropic` | Model provider |
| `-system` | | Extra system prompt |
| `-think` | off | Stream the model's thinking to stderr, dimmed |
| `-ctx` | `100000` | Token budget for history before older turns are summarized |
| `-mcp` | `.mcp.json` in `-dir` | MCP servers config |

### Commands in the chat

| Command | What it does |
|---|---|
| `/model [provider][:model]` | Show or switch the model; the conversation carries over |
| `/count [text]` | Count tokens |
| `/compact` | Summarize older turns now |
| `/reset` | Forget the conversation |
| `exit` | Quit; background processes are stopped |

## Tools

| Tool | Approval | Notes |
|---|---|---|
| `list_dir`, `read_file` | no | Confined to `-dir` by the OS (`os.Root`); refuses secrets files like `.env`, `.aws/`, `.npmrc`, private keys and certificates, even through a symlink |
| `write_file`, `edit_file` | yes, with a diff preview | Confined to `-dir`; refuses secrets files and files over 1 MB; shows where a symlink really leads; replaces files atomically |
| `bash` | yes, with risk warnings | Real shell, **not confined**. API keys are left out of its environment (but a command runs as you, so it can still find them in other places, the harness's own process included), 30 s default timeout (up to 600 s), output capped at 10 KB |
| `bash_output`, `bash_kill` | no | Read or stop background processes the agent started (at most 5); all are stopped when the harness exits |
| MCP tools | yes | Every MCP tool call needs approval |

Each answer gets at most 20 model calls, so a loop that never ends gets stopped.

## MCP servers

Put a `.mcp.json` in the project (same format as Claude Code and Claude Desktop):

```json
{
  "mcpServers": {
    "everything": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-everything"]
    },
    "tavily": {
      "url": "https://mcp.tavily.com/mcp/?tavilyApiKey=${TAVILY_API_KEY}"
    }
  }
}
```

Values can reference environment variables as `${NAME}` or `${NAME:-default}`, so the file holds references, never secrets. A server whose variables are missing is skipped, and none may read the harness's own `ANTHROPIC_API_KEY`. Remote servers support static headers; OAuth isn't supported yet.

Starting a server runs a command on your computer, and a `.mcp.json` may come with a repository you just cloned. So the harness first shows what each server would run, connect to and read from your environment, and asks. A yes is remembered for that folder until the file changes (it doesn't cover scripts the file points to). A config you name with `-mcp` counts as approved. Remote servers must use `https`, except on `localhost`.

Every connected tool's description is sent with every request. Tavily's 5 tools took a "say hi" from 1,144 to 4,114 input tokens, so connect only what you need.

## How it works

```
cmd/cli            terminal front end: flags, REPL, approval prompts
internal/agent     wires a provider, the tools and MCP servers into a session
internal/harness   the loop: call the model, run the tools it asks for, send the results back
internal/llm       provider-neutral messages, blocks and the Provider interface
internal/provider  registry and the Anthropic Messages adapter (raw HTTP + SSE streaming)
internal/tools     files, bash, background processes
internal/mcp       MCP client: stdio and streamable HTTP
internal/proc      process groups, env allowlist
internal/text      cutting text without breaking UTF-8
```

The engine never prints anything itself; it returns results and events. The terminal is one front end, and a web or desktop UI can sit on the same core.

## What building it taught me

- **The model remembers nothing.** Every call resends the whole conversation. One Next.js task took 10 calls, with input growing from 1,700 to 11,144 tokens per call: 71,041 in total.
- **The model never touches your files.** It asks for an action and your code decides, so guardrails belong in code, not in prompts. Asked to read `../secret.txt`, the model was stopped by the OS, not by its manners.
- **`-dir` is not a sandbox.** Asked to tidy "my Downloads folder" from a test folder, the model went to the real `~/Downloads` through `bash`. The harness flagged every command with "⚠ reaches outside the project"; an auto-approving demo script said yes. Once an agent can run commands, the approval prompt is the only wall.
- **Tool descriptions are prompts.** Rewording the `bash` description took a 4B local model from a failed Next.js scaffold (six blind directory listings, then a false "done") to a working one in 36 seconds. Same model, different words.
- **Trust the tool log, not the summary.** Small models report success over a failed command, or describe an edit they never made.
- **Signed thinking breaks naive compaction.** After summarizing old turns, the API rejected the request: thinking blocks are bound to the exact history they came from. Fix: drop thinking from the turns that are kept.
- **A summary is untrusted too.** Compaction used to put the summary in the system prompt, so text planted in a web page could come back as an instruction. It now travels as a user message marked as background.
- **The model doesn't know what day it is.** Without the date in the system prompt, it searched the web for "latest version of Next.js 2025".

## Roadmap

- v0.2: a sandbox for `bash`; MCP auth helpers; an MCP server for a real payments ledger
- v0.3: evals, including adversarial cases like duplicate refunds; retries; structured output
- v0.4: the same agent on the Claude Agent SDK, compared; cost and logging

## License

MIT
