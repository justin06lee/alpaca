<div align="center">

<img src="assets/alpaca.svg" alt="alpaca" width="460" />

# alpaca

**Run open-weight models yourself and reach them from every machine you own.**<br>
*One binary installs the weights, runs them, serves an OpenAI-compatible API, and codes with you in any folder — fully local.*

</div>

---

## Setup

Build alpaca and put it on your PATH (see
[Building and installing](#building-and-installing) for the details):

```sh
make install
```

Then run a model. alpaca runs models itself, with
[llama.cpp](https://github.com/ggml-org/llama.cpp); the first model you install
fetches that engine too:

```sh
alpaca run qwen3-8b
```

That installs the model if it is missing — with a progress bar — and opens the
chat on it. The names come from the
[model catalogue](https://justin06lee.github.io/alpaca), a list of GGUF builds
gathered from Hugging Face with the command for each. `alpaca install` fetches
without chatting, from anywhere:

```sh
alpaca install qwen3-8b                   # from the catalogue
alpaca install llama3.2                   # from Ollama's library
alpaca install hf:bartowski/Qwen3-8B-GGUF  # from Hugging Face
alpaca install --from-ollama              # whatever Ollama already has here
```

Models Ollama already downloaded are hard-linked out of `~/.ollama`, so they
cost no download and no disk space, and Ollama does not need to be running —
or installed — to use them. See [Models](#models) for every source.

On the machine with the models, chat:

```sh
alpaca chat
```

Run it inside a project and the model works there: it reads and searches the
files, edits them and runs commands, asking you first before anything changes
(see [Working in a folder](#working-in-a-folder)).

With nothing linked yet, that runs the models on this machine. `--local` forces
the same thing even when a remote server is already the default.
`alpaca ask --local` and `alpaca models --local` are the one-shot versions. The
model you pick is remembered for next time.

Web search is one install away: `alpaca install search`, or open the
**search** control in a chat (or type `/install search`) and it installs
itself. See [Web search](#web-search).

To use that model from your other machines, publish it and link them:

```sh
alpaca serve
```

It prints a connect string. On every other machine, paste it once:

```sh
alpaca link alpaca1:eyJpIjoi...
alpaca chat
```

That is the whole setup for a remote machine. The connect string carries the
API key, the pinned certificate, and every route to the server, so there is
nothing else to configure and nothing to re-enter later. Linking makes that
server the default when the default was this machine, so the next
`alpaca chat` reaches the machine you just linked. `alpaca chat --local` still
uses the models here. Each linked server remembers its own model and system
prompt.

### Trying it without a server

To see what the interface looks like before setting any of that up:

```sh
alpaca chat --demo
```

That runs the real chat interface against a canned server inside the binary —
no gateway, no engine, no network. Streaming, markdown, the model picker, saved
chats, and the web-search status line all behave as they normally do; only the
replies are fake. Ask for **code** or **markdown**, or mention **search**, to see
different parts of the renderer.

Demo sessions are written to a temporary directory and deleted on exit, so
poking at it never mixes fake conversations into your real history.

## Models

`alpaca install` takes a model from wherever it is:

| You type | What happens |
| --- | --- |
| `qwen3-8b`, `qwen3-8b:q8_0` | A name from the [catalogue](https://justin06lee.github.io/alpaca): its Hugging Face weights at the default quantization, or the one named. Installed under that name |
| `llama3.2`, `qwen3:8b`, `nanbeige/Nanbeige4.3-3B:bf16` | Ollama naming, for a name the catalogue does not have. Linked from `~/.ollama` if Ollama has it, otherwise downloaded from Ollama's registry — no daemon either way |
| `hf:owner/repo` | A Hugging Face GGUF repository. Picks `Q4_K_M` (then the nearest sensible quantization) |
| `hf:owner/repo:Q8_0` | That quantization. `hf.co/owner/repo:Q8_0` and a `huggingface.co` link work too |
| `hf:owner/repo/path/file.gguf` | That exact file |
| `https://host/model.gguf` | Any GGUF on the web |
| `./model.gguf` | A file on this machine, linked into place |
| `engine` | llama.cpp itself (done for you with the first model) |

`alpaca install --from-ollama` links every model in Ollama's store at once.
`OLLAMA_MODELS` is honoured when the store is somewhere else.

- **Linking, not copying.** Weights already on this machine are hard-linked
  (symlinked across filesystems), so an 8 GB model costs nothing to bring over
  and keeps working if Ollama is uninstalled. `alpaca remove` only removes the
  link.
- **Downloads are checked and resumable.** Each file is verified against the
  SHA-256 its source publishes — Ollama's layer digests, Hugging Face's LFS
  hashes — and a broken or tampered file is deleted rather than installed.
  An interrupted install resumes where it stopped.
- **Only GGUF.** Anything that is not a GGUF model file is refused after
  download. A model sharded across `-00001-of-0000N` files is fetched whole; a
  vision projector (`mmproj`) in the same repository comes along, so the model
  can read images. Speculative-decoding sidecars beside a model (`mtp-…`,
  `dflash-…`, drafts) are never taken for it, and a file holding only a few of
  its model's layers is refused.
- **Gated Hugging Face repositories** need `HF_TOKEN` set to an access token.
  It is sent to Hugging Face only, never to a CDN or any other host.
- `--name` installs under a name of your choosing; `--profile NAME` installs on
  a linked server instead of this machine.

Inside the chat interface, `/install <model>` and `/remove <model>` do the same,
and the model picker (`ctrl+p`) ends with an *install a model…* row. They act on
whichever machine you are chatting with, so a laptop linked to a desktop
installs onto the desktop. A chat with no model yet switches to the one just
installed.

`alpaca models` lists what is installed, and where it came from;
`alpaca show <model>` takes one apart — architecture, layers, tensor types,
the GGUF header, its settings and the exact `llama-server` command it runs
with (`--template` prints its chat template, `--json` everything).

### The catalogue

[justin06lee.github.io/alpaca](https://justin06lee.github.io/alpaca) lists the
most downloaded GGUF builds from ggml-org, the labs' own accounts, unsloth,
bartowski and lmstudio-community — one entry per model, with its sizes, what it
can do (tools, thinking, vision), every quantization and the command for each.
`go run ./cmd/catalog` gathers it; CI refreshes it daily and publishes the site
from `site/`. alpaca fetches the list only to look up a name you asked to
install, and keeps it for a day.

### The engine

Models run in [llama.cpp](https://github.com/ggml-org/llama.cpp)'s
`llama-server`, release v1.1.1 (build b12977), pinned in alpaca with a SHA-256
per platform. alpaca starts one `llama-server` per loaded model and talks to it
over loopback only, with a key minted for that process alone; its web UI,
downloader and agent tools stay off, and any `LLAMA_*` setting in your
environment is kept away from it. Metal is used on Apple silicon; Linux and
Windows get the CPU build — point `ALPACA_ENGINE` at your own CUDA, ROCm or
Vulkan `llama-server` to use a GPU there.

One chat model and one embedding model are loaded at a time; a model idle for
five minutes is unloaded, and quitting stops everything alpaca started.

### Settings

Every llama.cpp knob worth having is a named setting: context and KV cache,
GPU layers and splits, threads, every sampler, repetition penalties and DRY,
reasoning budget, RoPE and YaRN, speculative decoding with a draft model —
about 75 in all, each checked before it is saved.

```sh
alpaca config                             # every setting, grouped, and where its value comes from
alpaca config get min-p                   # one, explained
alpaca config set temperature 0.6         # for every model
alpaca config set ctx 32768 cache-type-k=q8_0 --model qwen3-8b
alpaca config unset temperature
alpaca chat --set temperature=0.2         # this session only (also ask, run, serve)
```

A value set for one model beats the all-models one, which beats the model's
own recommendation (from its GGUF or Modelfile), which beats llama.cpp's
default; `--set` beats them all for one run. Load settings restart the model
on its next reply; sampling settings apply to the next reply. `extra-args`
passes any other `llama-server` flag through, except those that would undo
the engine's privacy — its address, key, tools, web UI or downloads. In a
chat, `ctrl+o` opens the same list as a panel, where `←`/`→` tweak a value in
place; settings live in
`settings.json`, and a linked server's are changed with `--profile`.

| Older setting | Default | |
| --- | --- | --- |
| `alpaca serve --ctx N` / `ALPACA_CTX` | 8192 | context window in tokens (never more than the model supports) |
| `alpaca serve --keep-alive 10m` / `ALPACA_KEEP_ALIVE` | `5m` | how long an idle model stays loaded; `-1s` keeps it forever |
| `ALPACA_GPU_LAYERS` | as many as fit | layers offloaded to the GPU |
| `ALPACA_ENGINE` | the installed build | a `llama-server` of your own |

`alpaca status` shows the engine, the installed models, and any Ollama models
not linked yet.

### Using an Ollama daemon instead

`--ollama URL` on `chat`, `ask`, `models` and `serve` runs everything through
an Ollama daemon, as alpaca did before it had its own engine. Models are then
Ollama's to manage: `/install` and `alpaca install --profile` are refused
against such a server.

## Fully local

Nothing leaves the machine unless you ask for it:

- **Installs** download from the source you name, and nothing else. They
  identify themselves only as `User-Agent: alpaca/<version>`, plus your
  `HF_TOKEN` when you set one, sent to Hugging Face alone.
- **Web search**, when a server is started with `--search`, queries the
  SearXNG instance you host. Result pages are never fetched.
- **The model's computer**, when you switch it on, talks to your own hollow
  host and nothing else; setting a host up downloads hollow from its GitHub
  release, and the host downloads Alpine Linux and its packages for the image. The desk browses the web on the model's behalf, and
  what it reads comes back into the conversation like any tool's output.
- **On your own network**, `alpaca serve` announces itself over mDNS and asks
  your router to forward its port (`--no-mdns`, `--no-portmap` turn those off).

There is no telemetry, no update check, and no account. The engine runs with
`--offline`, so llama.cpp cannot fetch anything either. Prompts and replies stay
in `~/.config/alpaca/sessions` and in the memory of the process answering them.

## How it finds the server

You paste one string; after that the address is alpaca's problem, not yours. On
every launch the client races each route it knows and keeps whichever answers
first.

<img src="assets/banner.svg" alt="One machine runs the model and streams tokens to client terminals over lan, tailnet, and tls." width="820">

| Route | Transport | When it wins |
| --- | --- | --- |
| Last known good | as before | Nothing moved since last time — the usual case |
| mDNS discovery | TLS, pinned | Same network, but the server's IP changed |
| LAN hints | plain HTTP | Same network, multicast blocked |
| Public endpoint | TLS, pinned | You are somewhere else entirely |

Discovered routes use pinned TLS even on the LAN: a hint you pasted is
something you vouched for, but an mDNS answer is just a claim from the network,
so whoever answers has to present the pinned certificate before the client will
talk to it.

The public candidate starts 300 ms late on purpose. Without that stagger it
sometimes wins a race it should lose — reaching a machine in the same room by
going out to the internet and back. The delay costs nothing when LAN works,
because the public probe is never opened.

Every probe checks the server's identity, not just that something answered. A
LAN hint captured months ago may now point at whatever machine DHCP handed the
address to since.

Because addresses change but identity does not, a connect string keeps working
across reboots, DHCP leases, and moving between networks. You only need a new
one if you rotate the key or the certificate.

## Reaching it from outside your network

In order of preference:

1. **Tailscale.** If the server is on your tailnet it already works from
   anywhere, with WireGuard doing the encryption. Nothing to configure — alpaca
   picks up the tailnet address by itself.
2. **IPv6.** Most home connections have a globally routable IPv6 address, which
   needs no port forwarding at all. alpaca offers it automatically over TLS,
   though your router firewall may still want an inbound rule.
3. **UPnP / NAT-PMP.** If enabled on the router, alpaca requests a port forward
   at startup and renews it while running. Many routers ship with this off, and
   it cannot work behind carrier-grade NAT; alpaca detects that case and says so
   rather than advertising an address that silently fails.
4. **A manual port forward.** Forward a port yourself and start with
   `alpaca serve --public your.address:8080`.

Anything outside your LAN or tailnet is always TLS.

## Security

- **One API key**, generated on first run and required on every endpoint except
  the health check. Compared in constant time.
- **TLS with certificate pinning.** The self-signed certificate is pinned by
  SHA-256 fingerprint inside the connect string, so there is no certificate
  authority to trust and nothing to renew. That is stronger than ordinary CA
  validation here: a mis-issued public certificate for your address is still
  rejected.
- **Plain HTTP only on networks that are already private** — RFC 1918, IPv6
  unique-local, and Tailscale. Anything internet-routable is TLS-only, including
  a public IPv6 address on the server itself. The client enforces the same
  boundary on its side, and mDNS-discovered routes are always pinned TLS.
- The connect string **contains the API key**. Treat it like a password.
- Revoke everything with `alpaca serve --rotate-key` (or `--rotate-cert`). Every
  previously linked machine then has to re-link.

`alpaca serve` binds all interfaces by default so other machines can reach it.
Use `--bind 127.0.0.1` if you only want local access.

## Default model

`alpaca serve --model gpt-oss:20b` names the model new chats should start on.
It is listed first in `/v1/models`, which is what alpaca's TUI (and most
OpenAI clients) adopt for a fresh session — without it, the most recently
installed model comes first, and a freshly installed embedding model would end
up the default.
The choice persists in `server.json`, so the flag only needs passing once; a
prefix works (`--model gpt-oss`), and `--model ""` clears it.

## Web search

The model can look things up. The gateway runs the searches itself, so every
client gets the capability with nothing to configure — the TUI, `alpaca ask`,
curl, an OpenAI SDK.

Searches go through [SearXNG](https://docs.searxng.org), a metasearch engine
alpaca installs and runs for you, privately, on the machine with the models:

```sh
alpaca install search
```

or, in a chat, open the **search** control at the composer's foot — it reads
`not installed` until then — or type `/install search`. Either way the install
happens on the machine serving the models (this one, chatting locally), the
composer's top edge turns into a progress bar while it downloads — the status
bar names each step — and search is on the moment it finishes, with no
restart. Model installs (`/install llama3.2`) get the same bar.

What it installs, all inside alpaca's config folder (`search/`, about 225 MB):
a pinned [uv](https://docs.astral.sh/uv/), a Python of its own (whatever
Python the machine has is left alone), and a pinned SearXNG, each download
checked against a SHA-256 recorded in alpaca. SearXNG then starts on the first
search — a few seconds — listening on loopback only, on a port and with a
secret picked for that run, and stops with alpaca. Nothing leaves the machine
until the model searches; then only the search itself, from SearXNG to the
engines it asks. `alpaca remove search` deletes all of it.

`alpaca serve --search none` keeps search off even when it is installed. To
use a SearXNG you run yourself instead:

```sh
docker run -d --name searxng -p 8888:8080 searxng/searxng
alpaca serve --search searxng --search-url http://localhost:8888
```

**SearXNG ships with JSON output disabled**, and returns `403` until you enable
it. In its `settings.yml`:

```yaml
search:
  formats:
    - html
    - json
```

For a local-only instance you may also need `server.limiter: false`. (The one
alpaca installs is set up this way already.) alpaca
detects that specific `403` and prints these instructions rather than making you
go looking.

Only the snippets SearXNG already returns are used — alpaca never fetches the
result pages. A search is one request from your machine rather than one per hit,
and repeated queries are cached for ten minutes.

`--search-results N` caps hits per query (default 5) and `--search-rounds N`
caps searches per reply (default 3). After that the tool is withheld so the
model has to answer.

### On small models deciding when to search

Automatic search is a convenience, not a guarantee. Measured on `llama3.2:3b`,
the decision to reach for the tool is close to a coin flip on anything
borderline: the same prompt run twice can go either way, and two quite different
tool descriptions scored identically over the same set. Sampling noise dominates.

So when you actually need a lookup to happen, ask for it directly:

```
/search go 1.26 release notes
```

That always runs and folds the results into the conversation. There's a
`POST /api/search` endpoint behind it if you want it from a script. Larger
tool-tuned models make much better use of automatic search.

## Using it from other tools

The gateway speaks the OpenAI API, so most existing tooling works by pointing a
base URL at it:

```sh
curl http://192.168.1.20:8080/v1/chat/completions \
  -H "Authorization: Bearer alp_..." \
  -H "Content-Type: application/json" \
  -d '{"model":"llama3.2:latest","messages":[{"role":"user","content":"hello"}]}'
```

```python
from openai import OpenAI

client = OpenAI(base_url="http://192.168.1.20:8080/v1", api_key="alp_...")
client.chat.completions.create(
    model="llama3.2:latest",
    messages=[{"role": "user", "content": "hello"}],
)
```

Implemented: `/v1/chat/completions` (streaming and buffered), `/v1/models`,
`/v1/embeddings`, plus `/healthz`, `/api/info`, `/api/search`, and for model
management `/api/pull` (`{"model": "<anything alpaca install takes>"}`,
answering with newline-delimited JSON progress) and `/api/remove`. A file path
is only accepted by `/api/pull` from the server's own machine.

Supported request fields include `temperature`, `top_p`, `seed`, `stop` (string
or array), `max_tokens` and `max_completion_tokens`, `response_format:
json_object`, `stream_options.include_usage`, and multimodal `content` arrays
carrying base64 `data:` image URLs. Remote image URLs are refused rather than
fetched — fetching them would turn the gateway into an SSRF proxy into your
network.

Replies carry the answer only. A reasoning model's thinking is left out,
whether the engine separates it or the model writes it inline in a
`<think>…</think>` block at the head of its reply — so it is not shown, not
saved with the chat, and not sent back to the model on later turns.

## Working in a folder

`alpaca chat` works in the folder you start it in. The model gets six tools:

| Tool | What it does | Asks first |
| --- | --- | --- |
| `read_file` | Reads a file with line numbers, a page at a time | Only outside the folder |
| `list_files` | Lists the files, the way git sees them when it is a repository | Only outside the folder |
| `search_files` | Finds a regular expression across the files | Only outside the folder |
| `write_file` | Creates a file or replaces its content | Always |
| `edit_file` | Replaces exact text in a file; refuses text that is missing or ambiguous | Always |
| `run_command` | Runs a shell command in the folder, with a timeout | Always |

Each call shows in the transcript as it happens — `● edit main.go  +3 −1`,
with the diff under it, or a command's last lines of output. The model carries
on after each step until it has an answer.

How much it may do before asking is the **permissions** control at the
composer's foot; `shift+tab` cycles it:

| Mode | What waits for your yes |
| --- | --- |
| `ask all` | Every step, reads included |
| `ask` (the default) | Writes, edits, commands, and anything outside the folder |
| `auto edits` | Commands and anything outside the folder; file changes inside it just happen |
| `yolo` | Nothing — edits and commands run without asking |

A step that waits takes the composer's place, with what it will change: `y`
runs it, `a` runs it and every later one of its kind in this chat, `n`
declines it and hands the turn back to you, and `shift+tab` changes the mode —
to one that would not ask, and the step goes ahead. `esc` stops a command that
is running. Every chat starts in `ask`; `alpaca chat --permissions auto-edit`
starts in another mode, and `alpaca chat --yolo` in yolo.

#### A computer of its own

The model can have its own computer: a **desk**, a small Linux VM with a
screen, Chromium, a terminal, python3 and git. It is not your machine and not
the project folder, so it can browse, install things and run programs without
touching either.

Desks run on a [hollow](https://github.com/justin06lee/hollow) host: this
machine, if it is an Apple silicon Mac or x86_64 Linux with KVM, or any Linux
machine with KVM on your network. There is nothing for you to install: alpaca
fetches hollow itself, a pinned release checked against a SHA-256 the way
llama.cpp is, and [bangboo](https://github.com/justin06lee/bangboo), the part
that talks to hosts, is compiled in.

Open the **computer** control at the composer's foot, or type `/computer`, and
alpaca lists where desks can run: the hosts it already has, this machine, and
every Linux machine and Mac on your Tailscale network, marked with whether
hollow runs there. Pick one with the arrows and `enter`, or click it:

- a machine that **runs hollow** is added on the spot: alpaca fetches its
  connect code over ssh (as you, then as root), the way you would by hand;
- a machine with **no hollow yet** is set up when you pick it a second time,
  with progress in the bar on the composer's top edge:
  - **this machine**: alpaca downloads hollow and builds a desk image, about
    2.4 GB and a few minutes to twenty depending on your link. After that its
    host runs only while a chat is open, on loopback, and stops with the chat;
  - **a Linux machine** on the tailnet: alpaca sends hollow over ssh and
    installs it there as a service (as root, or with a sudo that asks no
    password), then has it build its image. Another Mac has to start hollow
    itself;
- a host alpaca already has becomes where the model's desks start;
- **off** switches the computer off.

The control then shows the host in use, and the choice is remembered. The same
from the command line:

```sh
alpaca computer scan        # the machines on your tailnet, and which run hollow
alpaca computer add here    # run desks on this machine
alpaca computer add tenet   # add a machine by name, setting hollow up if it has none
alpaca computer add CODE    # or from a connect code (`hollow connect` prints one)
alpaca computer use tenet   # start the model's desks there
alpaca computer             # the hosts alpaca has, and the desks running
alpaca computer rm tenet    # forget one
```

A desk on a Mac is a 1 GB arm64 Linux VM, and that memory is not handed back
while it runs: with a large model loaded on a 16 GB Mac the host may say there
is not enough memory for a desk. A desk on a Linux host is x86_64.

Where ssh cannot reach a machine, `/computer add CODE` adds it from a code you
paste. While the computer is on, each request carries eleven more tools, cut
down so a small local model can follow them:

| Tool | What it does |
| --- | --- |
| `desk_new` | Starts the desk (about 20 seconds) with Chromium open on a new tab, or reattaches to it |
| `desk_open` · `desk_page` | Opens a page, reads the page: text with numbered links, buttons and fields |
| `desk_click` · `desk_type` | Clicks a numbered element, types into a numbered field |
| `desk_screen` | The screen itself: clicks at coordinates, keys, scrolling, screenshots |
| `desk_shell` | A command on the desk (Alpine, user `bot`, passwordless sudo) |
| `desk_read_file` · `desk_write_file` | Files on the desk |
| `desk_view` | A link for you to watch the desk live and take it over |
| `desk_close` | Stops the desk |

In `ask` each desk action waits for your `y`, and `a` allows every desk action
for the rest of the chat. In `auto edits` they just happen, since the desk is
the model's own machine. `yolo` asks nothing. Logins stay out of the
conversation: the model types `{{github}}` and the host fills in a password
stored there with `hollow secret set`.

When the model takes a screenshot, the picture is drawn in the chat under the
step that took it: at full resolution in Ghostty and kitty, which show images
through Kitty's graphics protocol, and in half blocks, two pixels a cell,
everywhere else (and inside tmux). `ALPACA_IMAGES=blocks` or `=kitty` decides
instead. A click on the picture opens it full size.

A web address or file path in the chat underlines when the pointer is over it,
and a click (or ⌘-click) opens it. The chat holds the mouse, so it does this
itself: a terminal tells it nothing about ⌘, so the underline shows on any
hover, and the terminal's own links would need ⌘-shift.

Each folder's chats get their own desk, named `alpaca-` and the folder's name.
It stays up for the whole chat and is closed when the chat ends, whether or not
the model remembered to close it. Screenshots are saved in
`~/.config/alpaca/screens`, with the newest 60 kept. alpaca does not send them to
the model yet, so for now the model works from page text and command output.

#### Letting the model change llama.cpp settings

The model can read and change the [settings](#settings) of the model it runs
on — "use a 32k context", "make it less random", "turn flash attention on" —
but only on a message you allow it for. Press `ctrl+x` before sending: the
controls row's last item turns to **settings model may change**, and that one
message (with the tool steps it sets off) carries two extra tools,
`get_settings` and `set_settings`. The next message goes without them again,
and a settings call on any message you did not allow is refused. A change
still waits for your `y` like an edit does — in `ask`, `ask all` and
`auto edits` — showing each key and its new value; only `yolo` lets it go
straight through. It goes through the server like the settings panel does, so
it can change this model's settings or every model's, but never
`extra-args`, which only you can set.

The tools run where the chat runs: when the model lives on another machine,
the files it works on are still this machine's, and nothing but the
conversation crosses the network. The model is told the folder, the system,
the git branch and what sits at the top of the project, and reads the
project's `AGENTS.md` (or `CLAUDE.md`) when there is one.

A model needs tool support to use any of this — most recent instruction-tuned
ones have it, and the chat says so when one does not. `alpaca chat --no-tools`
turns it off: the model only talks.

The gateway speaks standard OpenAI tool calling, so any OpenAI client can
bring its own tools: `tools` in the request reach the model, and calls to
them come back as `tool_calls` with `finish_reason: "tool_calls"`. The
server's own web search still runs on the server; `"web_search": false`
keeps it out while leaving the client's tools in.

## The chat interface

The composer's foot holds the controls: the model, how hard a reasoning
model thinks (**effort**: auto, off, low, medium, high), how much it may do in
the folder before asking (**permissions**, see
[Working in a folder](#working-in-a-folder)), whether it has a
[computer of its own](#a-computer-of-its-own), and whether it may search the
web. On a narrow screen the computer control makes way while it is off, and
`/computer` still opens its list. Press `↓` from the last line of your message to step onto
them: `←`/`→` or `h`/`l` move along the row, `enter` (or `↓`/`j`) opens one and
lays its choices out in the row, `esc` (or `↑`/`k`) goes back. A click works
too, and the first three have their own keys below; each server remembers its
effort and search choices. Effort reaches models that support it — "off" turns
thinking off for any model with a thinking switch.

| Key | Action |
| --- | --- |
| `enter` | Send |
| `ctrl+j` | Newline (see [shift+enter](#shiftenter) below) |
| `esc` | Stop generating or a running command, or clear the composer |
| `ctrl+p` | Switch model — a popup over the chat |
| `ctrl+t` | Cycle thinking effort: auto, off, low, medium, high |
| `shift+tab` | Cycle permissions: ask all, ask, auto edits, yolo |
| `y` / `a` / `n` | Allow a write, edit, command or desk action · always in this chat · decline |
| `↓` from the last line | Step onto the controls — model, effort, permissions, computer, search |
| `ctrl+n` | New chat |
| `ctrl+s` | Browse saved chats — a drawer beside the chat |
| `ctrl+r` | Regenerate the last reply |
| `ctrl+x` | Let the next message change llama.cpp settings ([more](#letting-the-model-change-llamacpp-settings)) |
| `ctrl+y` | Copy the last reply |
| `ctrl+g` | Copy the last code block — or click `⧉ copy` on any block |
| `ctrl+v` | Paste from the OS clipboard — images included |
| mouse wheel, `pgup` / `pgdn`, `ctrl+u` / `ctrl+d` | Scroll |
| `?` | All keys |
| `ctrl+c` | Quit |

Slash commands do the same things, plus `/search <query>` when the server has
search enabled: `/model`, `/new`, `/sessions`, `/system`, `/retry`, `/copy`,
`/clear`, `/search`, `/graph`, `/stats`, `/help`, `/quit`. `ctrl+o` (or `/settings`,
or **settings** at the end of the composer's controls) opens llama.cpp's
settings for the chat's model; `tab` switches to all models. `↑`/`↓` or `j`/`k`
move; `←`/`→` or `h`/`l` change the value in place — a number steps, a switch
flips, a choice moves along — and it saves when you stop; `enter` types a value
instead; `x` clears it; `c` shows only what you have changed; `/` finds one.

`/system <text>` sets the system prompt. It is remembered for that server, so
every new chat there starts with it — the transcript says so at the top — until
a bare `/system` clears it. A saved chat keeps the prompt it was written with.

The composer grows with what you type, up to about a third of the screen, and
scrolls inside its frame past that — the cursor stays in view either way.

Pasting more than a few lines stages the paste as a chip above the input —
`[#1 · 42 lines pasted]` — instead of flooding the composer; the full text
still travels with the message when you send. Dropping an image file onto the
terminal stages it the same way, and so does `ctrl+v` with an image on the
clipboard — a screenshot, something copied from a browser. The terminal's own
paste (`cmd+v`) only ever transmits text, so `ctrl+v` asks the OS clipboard
directly: an image becomes an image chip, and anything else pastes as normal.
On Linux this needs `wl-clipboard` (Wayland) or `xclip` (X11).

Press `↑` from the top of the input to focus the chips, `←`/`→` to move
between them, `enter` to open one in a popup — pasted text scrollable in full,
images downsampled to coloured terminal cells, with `o` opening the image
full-res in your system viewer — and `backspace` to remove one. (An image over
64 megapixels is not previewed; `o` still opens it.) Image
previews are local only: the chat connection is text-only, so the model is
told an image was attached but never receives it.

Replies render their fenced code in framed blocks: a header rule names the
language and carries a `⧉ copy` control you can click with the mouse — it
flashes `✓ copied!` when the copy lands — and `ctrl+g` copies the newest
block without reaching for it.

Long sent messages fold in their bubble (`… +26 more lines`); click any of
your bubbles to read the whole message in a scrollable popup, `y` to copy it,
`esc` to close.

### Editing and branching

Click one of your bubbles and press `e`: the prompt comes back into the
composer — the frame turns yellow while the edit is armed — and sending it
branches the conversation at that point. The old continuation is kept, not
overwritten. A branched prompt wears a yellow `✦ ‹ 2/2 ›` marker under its
bubble; click it again and `←`/`→` swap the whole tail of the conversation
between variants, with nested branches resuming exactly where you left them.
`esc` abandons an armed edit without touching anything.

Branches persist in the session file with the rest of the chat. Regenerating
a reply (`ctrl+r`) still replaces it in place — only editing a prompt forks.

### The conversation graph

`/graph` draws the whole conversation as a tree: every prompt (`●`) and reply
(`○`) compressed to one line, forks fanned out sideways with a `✦`, the live
branch bright and the abandoned ones dimmed. `↑`/`↓` or the wheel move,
`enter` or a click jumps to that message in the chat — switching branches on
the way when it lives on an inactive one — and `esc` closes.

The one-line labels come from a **graphing model**: `/graph model` picks one
(`m` inside the graph does the same, `r` re-summarizes everything with it);
until you choose, the chat model does double duty. Each message is summarized
once, in the background while the graph is open, and the sentence is saved
into the session file — a message never changes after it is sent, so its
summary never goes stale.

Drag with the mouse to select text — in the chat, the composer, even inside a
popup. The highlight follows the drag, and releasing the button copies the
selection to the clipboard, exactly as it appears on screen. A keypress,
scroll, or click dismisses the highlight. (Your terminal's own selection
still works too, usually while holding a modifier such as `shift` or `fn` /
`alt`.)

### shift+enter

Terminals transmit `shift+enter` as a plain `enter` — the application never
sees the shift — so no TUI can support it natively. What every terminal *can*
do is send a newline for that key combination itself, which makes
`shift+enter` insert a newline exactly like `ctrl+j`:

**Alacritty** (`~/.config/alacritty/alacritty.toml`):

```toml
[keyboard]
bindings = [{ key = "Return", mods = "Shift", chars = "\n" }]
```

**kitty** (`~/.config/kitty/kitty.conf`):

```
map shift+enter send_text all \n
```

**WezTerm** (`~/.wezterm.lua`):

```lua
keys = { { key = "Enter", mods = "SHIFT", action = wezterm.action.SendString("\n") } }
```

**iTerm2**: Settings → Profiles → Keys → Key Mappings → `+`, record
`shift+enter`, choose *Send Text* and enter `\n`.

Chats are saved automatically as JSON under `~/.config/alpaca/sessions/`.
`alpaca chat` starts a new conversation each time, so old context never attaches
itself silently to an unrelated question — use `--resume` or `ctrl+s` to pick up
where you left off.

## Commands

```
alpaca run <model>            install a model if it is missing, then chat with it
alpaca run <model> "question" same, but answer once and exit
alpaca install <model>        install a model (see Models), and the engine with it
alpaca install engine         install llama.cpp, the engine that runs models
alpaca install search         install web search: a private SearXNG, run when needed
alpaca install --from-ollama  link every model Ollama has on this machine
alpaca remove <model>         uninstall a model (or `search`)
alpaca chat                   open the chat interface, working in this folder
alpaca chat --no-tools        same, but the model only talks
alpaca chat --yolo            same, and nothing asks first (--permissions MODE)
alpaca chat --local           chat with the models on this machine
alpaca chat --demo            open it with no server, using canned replies
alpaca serve                  start the API and print a connect string
alpaca link <connect-string>  save a server (also reads stdin)
alpaca ask "question"         one-shot answer on stdout
alpaca ask --local "question" same, with the models on this machine
alpaca models                 list models on the linked server, or this machine
alpaca show <model>           everything about a model, and how it runs
alpaca config                 llama.cpp's settings: list, get, set, unset, reset
alpaca computer               the model's own computer: its hosts and running desks
alpaca computer scan          the machines on your tailnet, and which run hollow
alpaca computer add NAME      add one as a host (or a connect code); also use, rm
alpaca status                 show the engine, the models, and which servers are reachable
alpaca profiles               list / remove / set default
alpaca discover               find alpaca servers on this network
```

`ask` is built for pipes:

```sh
alpaca ask "explain this error" < build.log
cat main.go | alpaca ask "review this" > review.md
```

Every command takes `--help`, and multiple servers are supported via `--profile`.

## Building and installing

```sh
make            # build and install onto your PATH
make build      # ./alpaca in the repo, nothing installed
make install    # install the binary just built
make update     # stop a running alpaca, replace everything installed fresh
```

`make install` builds first and installs that binary, so what lands on your PATH
is exactly what was just built. It picks the first directory that is both
writable and already on your PATH — `$GOBIN`, then `$GOPATH/bin`, then
`~/.local/bin`, then `/usr/local/bin` — and only reaches for `sudo` if the
target needs it.

```sh
make where      # show the version, the chosen directory, and what's installed
make uninstall  # remove it again
```

Override the destination with `make install BINDIR=/somewhere/else`. If the
chosen directory turns out not to be on your PATH, or an older copy of `alpaca`
elsewhere shadows the new one, `make install` says so rather than appearing to
succeed.

```sh
make test       # everything, with the race detector
make cross      # dist/ binaries for linux, macos, and windows
```

`make cross` covers `linux/amd64`, `linux/arm64`, `darwin/amd64`,
`darwin/arm64`, and `windows/amd64`. Or without make:

```sh
go build -o alpaca ./cmd/alpaca
GOOS=linux GOARCH=arm64 go build -o alpaca-linux-arm64 ./cmd/alpaca
```

There is no cgo, so deploying to another machine — an arm64 Ubuntu box, a
Raspberry Pi — means copying one file and running `alpaca install engine` there,
which fetches the llama.cpp build for that platform.

## Where things live

Everything sits in `~/.config/alpaca` (override with `ALPACA_HOME`):

```
models/          installed models, one directory each  (ALPACA_MODELS moves it)
engine/          the llama.cpp build that runs them
server.json      this machine's identity and API key   (serve)
certs/           self-signed certificate and key       (serve)
profiles.json    linked servers, and this machine      (clients)
sessions/        saved chats                           (clients)
computer/        the hollow hosts desks run on and their tokens, the pinned
                 hollow itself, and this machine's desk image  (about 2.4 GB)
screens/         the model's desk screenshots, newest 60
```

Each model directory holds its weights (or links to them) and a `model.json`
describing where they came from, their size, quantization and context length.

Files are `0600` and written atomically, so an interrupted save cannot corrupt a
key or lose history. A `profiles.json.lock` sidecar serialises writers, so two
alpaca processes updating profiles at once cannot lose each other's changes.

## Troubleshooting

**"the local engine (llama.cpp) is not installed."** Run `alpaca install engine`,
or point `ALPACA_ENGINE` at a `llama-server` you already have.

**A model fails to load.** The error quotes llama.cpp's own reason. "unknown
model architecture" means this llama.cpp build does not support that model yet
— some models in Ollama's library run only on Ollama's own engine; use
`--ollama URL` for those. "out of memory" means the model, or its context, does
not fit: try a smaller quantization or `ALPACA_CTX=4096`.

**"cannot reach ollama."** Only with `--ollama`: the daemon is not running at
that address.

**"could not reach … on any known route."** Check that `alpaca serve` is still
running. If the server moved networks, `alpaca discover` will find it, or re-link
with a fresh connect string.

**Every route fails but ssh to the server works.** Something between you and
the server filters by port: a tailnet ACL that only opens specific ports, or a
router that restricts client-to-client traffic. Either open tcp:8080 to the
server (one line in the Tailscale admin console's ACL), or ride the port that
already works — a `ssh -N -L 18080:127.0.0.1:8080 server` tunnel, with
`127.0.0.1:18080` added to the profile's `lan` hints in `profiles.json`,
behaves exactly like a local route.

**The first connection on macOS fails, then works.** macOS asks for Local Network
permission the first time a binary talks to a LAN address, and blocks that
attempt while asking. Approve it and retry; this happens once per binary.

**"internet: unavailable."** The router has UPnP/NAT-PMP disabled, or you are
behind carrier-grade NAT. LAN and tailnet are unaffected — see
[Reaching it from outside your network](#reaching-it-from-outside-your-network).

**mDNS finds nothing.** Some networks block multicast and most VPNs do. The LAN
hints and public endpoint from the connect string still work; add
`--no-discovery` to skip the scan and save a couple of seconds.

**A model is missing.** Install it on the machine that serves it — from there
with `alpaca install qwen3`, or from any linked machine with
`alpaca install --profile NAME qwen3` or `/install qwen3` in the chat.

## License

MIT — see [LICENSE](LICENSE).
