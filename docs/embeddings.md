<!-- Describes the local embedding layer: what runs, what is checked, how the queue works and how to set it up. -->
# Embeddings

Embeddings let search match meaning as well as words. They are a core feature,
not a plugin: plugins never see them. Every chunk saved in the
[content store](content.md) is queued, embedded in the background and stored as
a vector. Keyword search works without them and is used whenever they are off
or not ready.

**Privacy.** By default embeddings run on this machine. No text is sent to any
other service. The only network use is an optional, user-started download of
the model file itself. An optional remote provider exists (see
[Remote provider](#remote-provider)); it is off by default and needs consent.

## How it works

1. Saving content creates chunks with state `pending`.
2. One worker (`Service.Run`) takes the newest pending chunks, eight at a time,
   builds the model's input (title and text for a passage, a search prefix for a
   question) and asks the engine for vectors.
3. Each vector is cut to the chosen size, scaled to length one, and stored with
   its model and size. The vector and the `done` mark are written in one
   transaction, so a restart never loses or doubles work.
4. A chunk the engine rejects (for example too long) is retried alone and, if it
   is rejected again, marked `failed` with the reason. Empty text is `skipped`.
   Any other error (engine down, model missing) leaves chunks `pending` and the
   worker waits ten seconds. Text longer than 12,000 bytes is cut before
   embedding; keyword search still sees all of it.

Vectors live in `content_vectors` and are deleted with their chunk. They are a
cache: clearing them loses nothing.

## Settings (stored in `embed_settings`)

| Setting | Default | Notes |
| --- | --- | --- |
| Enabled | on | Off stops the queue and unloads the engine; vectors stay. |
| Paused | off | **Pause** stops indexing at once (the batch in flight is cancelled, its chunks stay queued) and unloads the engine. Search keeps using the vectors already stored. **Resume** carries on. |
| Model | EmbeddingGemma 2 (Q8) | The catalogue is in `model.go`. |
| Vector size | 768 | 768, 512, 256 or 128. Smaller is cheaper to store and search. |
| Threads | 4 | CPU cores for day-to-day indexing. |
| Re-index threads | 4 | Used while a full rebuild runs. |
| Provider | local | `local` or `remote`, see [Remote provider](#remote-provider). |

Changing the model, the vector size or the provider clears all vectors and queues every chunk
again in one transaction (a rebuild). Changing threads or turning embeddings
on or off does not. **Clear** (after a confirmation) deletes all vectors and starts indexing again,
resuming a paused index; if embeddings are off, it only deletes. **Retry failed** queues failed chunks again.
A change made while a batch is being embedded cannot leak old vectors in: each
batch carries the settings generation it started under and is dropped if that
has moved.

`Service.Status` reports counts, the engine state, whether the model file is
ready, download progress, speed over the last two minutes and an estimate of
the time left.

## Remote provider

Off by default. Any service that speaks the common embeddings JSON protocol
(`POST` with `input` and `model`, answer `data[].embedding`) can be used instead
of the local engine. Code: `internal/embed/remote.go`. It sits behind the same
`Embedder` interface, so the queue and search work as before.

**Consent.** Text leaves the device, so nothing is sent until the user has
ticked a box and confirmed a dialog that lists what is sent: chat messages,
worker results and fetched pages, text of uploaded files, plugin record content
fields, sender, subject and text of accepted mail, and each search question. The
statement agreed to and the time are stored with the settings
(`remote_consent`, `remote_consent_at`). Consent is checked again before every
batch and every search; without it the worker fails with no request and no key
is read. Held, rejected or blocked mail and secrets are never indexed, so they
are never sent.

**Test before saving.** `POST /api/embeddings/remote/test` sends one fixed
sample (no user content) with the address, model and key typed on the page. It
reports latency, the vector size and, for the current chunk count, an estimate:
tokens (about a quarter of the bytes), time (batches times the measured
latency) and cost (only when a price per million tokens is entered). Saving is
accepted only for exactly the address and model that passed in the last 15
minutes, and the vector size is taken from that test, not from the browser.
Estimates are rough; the provider's own bill is what counts.

**Keys and egress.** The API key goes into the [secrets store](secrets.md)
(scope `embeddings`) and is never returned by the API (the state only says
whether one is stored), logged or put in an error. Requests go through
[httpegress](http-egress.md): https only, public hosts, only the saved host and
port, no redirects, no proxies.

**Sizes.** A provider's vector must have exactly the size seen in the test; a
chunk answered with another size is marked `failed`, never stored. Vectors carry
a tag made from the address and model, so vectors from different providers,
models or sizes are never mixed. Changing the provider, address or model clears
the vectors and re-embeds with progress; keyword search works meanwhile.

**Back to local.** Choosing the local provider withdraws consent at once: the
stored consent and key are deleted, provider vectors are cleared and the local
engine rebuilds them. Choosing the provider again needs a new test and consent.

## The engine

Falco starts llama.cpp's `llama-server` as a child process, only when there is
work, and unloads it after five idle minutes. It is started with `--embeddings
--pooling mean`, loopback only, offline, no web page, one request at a time and
the chosen thread count. What is enforced:

- the model file must match its pinned SHA-256 (checked at every start), and the
  engine archive matched its pinned hash when it was downloaded (an own binary is
  checked against `-embed-server-sha256` when that is given);
- the server listens on `127.0.0.1` and needs a random key, which is passed in a
  private file (mode 0600) in a temporary folder, not on the command line;
- the child gets a minimal environment, so no Falco secret reaches it;
- it runs in its own process group and the whole group is killed on stop;
- a failed start is retried with a growing delay (5 seconds up to 5 minutes).

What is not enforced: a memory ceiling or a network ban for the child. Both
depend on the container Falco runs in. Expect about 480 MB of memory while loaded.

### Setting up

Nothing needs building. Open Settings > System > Search index and press
Download. Falco fetches two things, once, over https, and checks each against a
pinned size and SHA-256 before using it (a mismatch deletes the file):

| Part | From | Size | Kept in |
| --- | --- | --- | --- |
| Engine: the official prebuilt llama.cpp Vulkan release `b13368` (built from commit `7b923e60`) for Linux x86-64 or ARM64 | `github.com/ggml-org/llama.cpp` releases | 24 to 29 MB | `<data>/runtime/b13368-vulkan/` |
| Model `embeddinggemma-2-Q8_0.gguf` (Apache-2.0), SHA-256 `2188ac1deca4b77dffefd603c2776a9d76d9d74ec01841392982ebb840b09135` | `huggingface.co` | about 310 MB | `<data>/models/embeddings/` |

From the engine archive Falco unpacks only `llama-server`, its licence and its
shared libraries (an allow-list of names; nothing else is written, and links
that leave the folder are ignored). The release picks the best CPU code at run
time, so one download suits any processor of that architecture. The engine
needs the usual system libraries (libstdc++, libgomp, OpenSSL, zlib), which
standard glibc-based Linux images (Fedora, Debian, Ubuntu) have; a very small
image may need `libgomp`. **Alpine and other musl-based images cannot run it**:
the program's loader is missing, which Linux reports as "no such file or
directory". When a start fails like that, the Search index page names the
missing loader or libraries.

Other setups:

- **Offline or other platforms:** copy the model into `<data>/models/embeddings/`
  and start Falco with `-embed-server /path/to/llama-server` (optionally
  `-embed-server-sha256 <hash of that binary>`). An own binary replaces the
  engine download. It can be built from llama.cpp with
  `cmake -B build -DLLAMA_CURL=OFF && cmake --build build --target llama-server -j`.
- **Updating the engine:** the pinned tag and hashes live in `runtime.go`; a new
  Falco release moves them, and the page then offers the engine download
  again. Until it is downloaded, search uses keywords only.

## Cost

Figures say where they come from. Nothing here is a promise for other hardware.

| What | Figure | Source |
| --- | --- | --- |
| Embedding speed, local engine | about 1.7 chunks/s on 2 cores, 3.3 on 4 (1000-character chunks), roughly linear in cores; 10,000 chunks take about 1.6 hours on 2 cores | measured once on one host during development |
| Memory while the engine is loaded | about 480 MB; unloaded after five idle minutes | same measurement |
| Model and engine on disk | about 310 MB and 24 to 29 MB | pinned file sizes |
| Storage per vector | 4 bytes times the size: 3,072 bytes at 768, 1,024 at 256 | by construction |
| Database growth per chunk with a vector, text excluded | about 4.2 KB at 768 and 1.5 KB at 256 (includes the chunk row and indexes) | `BenchmarkVectorStorage`, 5,000 chunks, one run |
| Meaning-search scan over 10,000 vectors | about 46 ms at 768 and 20 ms at 256 (read, unpack, compare) | `BenchmarkScan`, 12th Gen Intel i7-12700, one search at a time |
| Remote provider | latency, vector size and an estimate of time and cost for the current chunks | the Test button, measured live against your provider |

Run the benchmarks with
`go test ./internal/embed -run xxx -bench . -benchtime 1x`. They need no model
and do not measure the embedding engine itself; no CPU or latency figure for
the engine was re-measured on a 2-core container, so none is claimed beyond
the one above. The live speed, time left and counts are on the Search index
page (`Status`).

Backups: vectors live in the same SQLite database as everything else, so they
enlarge it and any backup of it. At 768 numbers, 100,000 chunks add roughly
420 MB to the database; 256 numbers add roughly 150 MB. They are a cache. To
shrink a backup, choose a smaller vector size or press **Clear** and back up
while the index is empty (search then uses keywords until it is rebuilt, which
takes the time above). Restoring a backup that includes vectors works at once;
one without them only needs the rebuild. Remote-provider vectors are stored the
same way, and the API key is not part of the vectors.

## GPU

The engine is the Vulkan build, so one download covers both cases. With a GPU
and its Vulkan driver visible it uses the GPU; otherwise it runs on the CPU.
Settings > System > Search index > Hardware shows which, using the engine's own
`--list-devices`, and lets you choose **CPU only**. When no GPU is found, the
page says what is usually missing, read from the machine:

- **No device:** in a container, pass the render device in (Podman:
  `--device /dev/dri`).
- **Device not openable:** give the container the device's group (Podman:
  `--group-add keep-groups`).
- **No Vulkan driver:** the image needs the Vulkan loader and your GPU's driver
  (Debian: `libvulkan1 mesa-vulkan-drivers`; Intel and AMD GPUs use Mesa).

If the engine will not start with the GPU, or fails or stops answering during a
batch (a server error, a crash, or no reply within four minutes), Falco switches
to the CPU, repeats that batch there, keeps using the CPU, and shows the reason
(with the end of the engine's log) on the page until the choice changes. On the
GPU path the engine's window is capped at 4096 tokens, because a very large
window makes small graphics chips reserve a huge scratch area. The
GPU path is local, like everything else here. NVIDIA's proprietary driver is
not covered by this build; use CPU only there. The GPU speed-up depends on the
hardware and has not been measured on every setup. Threads apply to the CPU path.

## Limits

- Search is a scan over the stored vectors, which is fine up to roughly
  100,000 chunks. A real index is a later step if needed.
- Vectors from different models or sizes are never mixed: each carries its model
  and size, and searches use only the current ones.
- The engine runs one request at a time; threads, not parallel requests,
  provide the speed.

## Tests

`go test ./internal/embed` uses a stand-in engine (the test program itself) and
needs no model. To run against the real engine and model:
`FALCO_TEST_LLAMA=/path/to/llama-server FALCO_TEST_MODEL=/path/to/model.gguf go test ./internal/embed -run TestRealEngine`.

## Search

`embed.Service.Search` is the one search entry point. It always runs the keyword
search. If embeddings are on, the model file is present and the engine answers,
it also embeds the question and compares it with the stored vectors (a plain
scan, fine up to about 100,000 pieces). The two ranked lists are merged by
reciprocal rank, so a piece that ranks well in either list, and best in both,
comes first. Each hit says how it was found: `keyword`, `meaning` or `both`.

If embeddings are off, no vectors exist yet, or the engine fails, the answer is
the keyword result alone, `Mode` is `keyword`, and a short `Note` says why when
it is a fault (never raw engine output). Vectors obey the same scope rules as
keywords: both build their filter with `content.ScopeFilter`.

The agent's `search` tool uses it for every area except chats ([search](search.md)) and
reports the `Mode` of each area. `SearchMode` takes a mode: `auto` (the default: meaning only when it is
ready, else keywords), `keyword` (never runs the engine; best for exact names
and codes), `meaning`, or `hybrid` (both, merged by reciprocal rank; what
`Search` does). Embedding runs on this machine and costs no model tokens; the
token cost is the excerpts returned. The settings page and the changes that start a re-index are described
below.

### Meaning status

`Service.MeaningStatus` answers "can search use meaning right now?" with one
cheap query: `off` (embeddings are switched off), `building` (chunks are still
`pending`, or a re-index is running, so meaning search is partial; `pending`
is the count) or `ready`. The agent's `search` tool shows it as
`meaning_search` and uses it to explain `not_covered` ([search](search.md)). A
failed read counts as `off`.

## The settings page

Settings > System > Search index (`GET/PUT /api/embeddings`) shows the on/off
switch, the model and vector size, the model file with a Download button (the
host is shown first; nothing is fetched until it is pressed), the progress,
rate and time left, failures, and the actions Pause or Resume, Clear and Retry failed.
Changing the model or vector size asks for confirmation, because it clears the
vectors and rebuilds them. The Embedding provider card holds the remote option
(address, model, key, price, Test, consent box and confirm dialog). The page is part of the core and is not reachable by
plugins.

## Not here yet

The plugin record store (content versus private data fields) is the next step.
