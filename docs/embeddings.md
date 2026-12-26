<!-- Describes the local embedding layer: what runs, what is checked, how the queue works and how to set it up. -->
# Embeddings

Embeddings let search match meaning as well as words. They are a core feature,
not a plugin: plugins never see them. Every chunk saved in the
[content store](content.md) is queued, embedded in the background and stored as
a vector. Keyword search works without them and is used whenever they are off
or not ready.

**Privacy.** By default embeddings run on this machine. No text is sent to any
other service. The only network use is an optional, user-started download of
the model file itself. An optional inference provider can be used instead (see
[Inference provider](#inference-provider)); it is off by default and needs consent.

## How it works

1. Saving content creates chunks with state `pending`.
2. One worker (`Service.Run`) takes the newest pending chunks, eight at a time,
   builds the model's input (title and text for a passage, the bare question
   for a search) and asks the engine for vectors. The built-in engine reads about
   1,800 bytes at a time, so a longer chunk is cut at natural breaks into
   pieces. Every piece is embedded and keeps its own vector, so meaning search
   sees all of a chunk and matches the one passage that is relevant (a chunk
   scores as its best piece).
3. Each vector is cut to the chosen size, scaled to length one, and stored with
   its model and size. The vector and the `done` mark are written in one
   transaction, so a restart never loses or doubles work.
4. A chunk the engine rejects (for example too long) is retried alone and, if it
   is rejected again, marked `failed` with the reason. Empty text is `skipped`.
   Any other error (engine down, model missing) leaves chunks `pending` and the
   worker waits ten seconds. Both local and provider embeddings split longer
   chunks into pieces, so the tail is not silently omitted.

Vectors live in `content_vectors` (one row per chunk and piece) and are deleted with their chunk. They are a
cache: clearing them loses nothing.

Search ranks all matching keyword and meaning chunk IDs once, before paging, so
every page slices the same ranking. Ties use chunk ID; only the selected page's
text is loaded. Ranking needs memory proportional to the number of
matching chunks. Agent search can group meaning-backed hits by item before
paging; keyword search and the chunk-level search API keep their existing
behavior. Meaning excerpts use the best-scoring piece, which can still contain
unrelated text.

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

The agent's `search` tool uses it for indexed areas, including chats ([search](search.md)), and
reports the `Mode` of each area. `SearchMode` takes a mode: `auto` (the default: meaning only when it is
ready, else keywords), `keyword` (never runs the engine; best for exact names
and codes), `meaning`, or `hybrid` (both, merged by reciprocal rank; what
`Search` does). Embedding runs on this machine and costs no model tokens; the
token cost is the excerpts returned. The settings page and the changes that start a re-index are described
below.

### Meaning status

`Service.MeaningStatus` answers "can search use meaning right now?" with one
summary: `off`, `unavailable` (including a status read failure), `building` (pending, failed, skipped or
truncated sources or chunks, or a re-index), or `ready`. The agent's `search` tool shows it as
`meaning_search` and uses it to explain `not_covered` ([search](search.md)).

## Settings (stored in `embed_settings`)

| Setting | Default | Notes |
| --- | --- | --- |
| Enabled | on | Off stops the queue and unloads the engine; vectors stay. |
| Paused | off | **Pause** stops indexing at once (the batch in flight is cancelled, its chunks stay queued) and unloads the engine. Search keeps using the vectors already stored. **Resume** carries on. |
| Model | Granite Embedding 97M Multilingual R2 (Q8) | The catalogue is in `model.go`; all three are Apache-2.0 and small: the 97M multilingual (52 languages, default), Granite Embedding Small English R2 (Q8) (47M, fastest) and Granite Embedding English R2 (Q8) (149M, more accurate in English). They take no query or document prefix and use CLS pooling. |
| Vector size | 384 | The model's own size (384; 768 for Granite English R2). None of these models lists shorter cuts, so there is no choice. |
| Threads | 2 | CPU cores for day-to-day indexing. |
| Re-index threads | 4 | Used while a full rebuild runs. |
| Provider | local | `local` or `inference`, see [Inference provider](#inference-provider). |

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

## Inference provider

Off by default. Instead of the local engine, an inference provider that is
already set up in Falco (see [inference](inference.md)) can embed the text. The
page lists the providers that can embed and the models each offers; the
provider's address, key and network approvals stay in the inference module, and
the index never holds them. Code: `internal/embed/provider.go` (the queue side)
and `internal/inference/embed.go` (the adapter operations `embed` and
`embedding_models`). It sits behind the same `Embedder` interface, so the queue
and search work as before. A provider on your own machine (for example Ollama)
is still a provider: consent applies to it too.

**Consent.** Text leaves the engine, so nothing is sent until the user has
ticked a box and confirmed a dialog that lists what is sent: chat messages,
assistant responses and review notes, worker results and
fetched pages, text of uploaded files, plugin record content fields, sender,
subject and text of accepted mail, memories the agent keeps (and the
suggestion search run on every message, see [memory.md](memory.md)), and each
content search question. The
statement agreed to and the time are stored with the settings
(`provider_consent`, `provider_consent_at`). Consent is checked again before
every request and every search; without it the worker fails with no request.
Existing provider consent that did not list chats, memories or to-dos must be renewed after a
fresh provider test; local indexing does not need consent. Consent now covers to-do group and
task names and descriptions, so consent given before that is no longer valid and no To-do text
is sent to a provider until it is renewed.
Held, rejected or blocked mail and plugin settings are excluded. Searchable
content is not automatically redacted; avoid putting secrets in it.

**Test before saving.** `POST /api/embeddings/provider/test` sends one fixed
sample (no user content) to the chosen provider and model. It reports latency,
the vector size and a time estimate for the current chunk count. Saving is
accepted only for exactly the provider and model that passed in the last 15
minutes, and the vector size is taken from that test, not from the browser.
Estimates are rough.

**Sizes and limits.** A provider's vector must have exactly the tested size; a
chunk answered with another size is marked `failed`, never stored. Requests go
four pieces at a time, each bounded to 12,000 bytes. Vectors carry a tag made from
the provider and model, so vectors from different providers, models or sizes
are never mixed. Changing the provider or model clears the vectors and
re-embeds with progress; keyword search works meanwhile. If the provider
refuses an input for good, that chunk is marked `failed`; other errors leave it
queued.

**Back to local.** Choosing the local provider withdraws consent at once: the
stored consent is deleted, provider vectors are cleared and the local engine
rebuilds them. Choosing a provider again needs a new test and consent.

## The engine

Falco starts llama.cpp's `llama-server` as a child process, only when there is
work, and unloads it after five idle minutes. It is the CPU-only build, started
with `--embeddings`, the model's pooling, loopback only, offline, no web page,
one request at a time, a 2,048-token window and the chosen thread count. It
runs at low scheduling priority (nice 10 on Unix), so the rest of the machine
stays responsive while it works. What is enforced:

- the model file must match its pinned SHA-256 (checked at every start), and the
  engine archive matched its pinned hash when it was downloaded (an own binary is
  checked against `-embed-server-sha256` when that is given);
- the server listens on `127.0.0.1` and needs a random key, which is passed in a
  private file (mode 0600) in a temporary folder, not on the command line;
- on Linux, once the engine answers, Falco reads `/proc` to check that the
  listening socket belongs to the child process it started, so another local
  user's process that grabbed the port in the meantime cannot impersonate the
  engine and receive the run key and the indexed text. When ownership cannot
  be determined (the kernel tables or the child's files are unreadable), the
  start fails rather than trust the answer. Off Linux no ownership check
  exists; there the loopback listener and random key are the safeguards;
- the child gets a minimal environment, so no Falco secret reaches it;
- it runs in its own process group and the whole group is killed on stop;
- a failed start is retried with a growing delay (5 seconds up to 5 minutes).

What is not enforced: a memory ceiling or a network ban for the child. Both
depend on the container Falco runs in. Expect roughly 150 to 300 MB of memory
while loaded, depending on the model (see Cost).

### Setting up

Nothing needs building. Open Settings > System > Search index and press
Download. Falco fetches two things, once, over https, and checks each against a
pinned size and SHA-256 before using it (a mismatch deletes the file):

| Part | From | Size | Kept in |
| --- | --- | --- | --- |
| Engine: the official prebuilt llama.cpp CPU release `b13368` for Linux x86-64 or ARM64 | `github.com/ggml-org/llama.cpp` releases | see `runtime.go` | `<data>/runtime/b13368-cpu/` |
| The chosen model, a Q8_0 GGUF file with a pinned SHA-256 (see `model.go`) | `huggingface.co` | 50 to 160 MB | `<data>/models/embeddings/` |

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
  `cmake -B build -DLLAMA_CURL=OFF -DGGML_VULKAN=OFF && cmake --build build --target llama-server -j`.
- **Updating the engine:** the pinned tag and hashes live in `runtime.go`; a new
  Falco release moves them, and the page then offers the engine download
  again. Until it is downloaded, search uses keywords only.

## Cost

Figures say where they come from. Nothing here is a promise for other hardware.
The built-in models are small (47M to 149M parameters) so that indexing is
light on the CPU: cost grows with model size times the text read, so a model
twice the size is about twice as slow. Nothing is left out to save time: all
text of every chunk is embedded. One user-reported run of the default model on a
desktop CPU, with the default 2 threads (4 while re-indexing), indexed about 3.3 to 3.7
chunks per second, and the CPU did not visibly strain; treat it as one data point. The
live rate and time left are on the Search index page.

| What | Figure | Source |
| --- | --- | --- |
| Memory while the engine is loaded | about 150 to 300 MB; unloaded after five idle minutes | rough, by model size |
| Model on disk | 50 to 160 MB | pinned file sizes |
| Storage per vector | 4 bytes times the size: 1,536 bytes at 384, 3,072 at 768. A chunk has one vector per 1,800 bytes of text, so an 8,000-byte chunk holds about five | by construction |
| Database growth per chunk with a vector, text excluded | about 4.2 KB at 768 and 1.5 KB at 256 (benchmark only, not a selectable size; includes the chunk row and indexes) | `BenchmarkVectorStorage`, 5,000 chunks, one run |
| Meaning-search scan over 10,000 vectors | about 46 ms at 768 and 20 ms at 256 (benchmark only, not a selectable size; read, unpack, compare) | `BenchmarkScan`, 12th Gen Intel i7-12700, one search at a time |
| Inference provider | latency, vector size and a time estimate for the current chunks | the Test button, measured live against your provider |

Run the benchmarks with
`go test ./internal/embed -run xxx -bench . -benchtime 1x`. They need no model
and do not measure the embedding engine itself, so no engine speed is claimed beyond
the engine. The live speed, time left and counts are on the Search index page
(`Status`).

Backups: vectors live in the same SQLite database as everything else, so they
enlarge it and any backup of it. At 768 numbers, 100,000 chunks add roughly
420 MB to the database. They are a cache. To
shrink a backup, press **Clear** and back up
while the index is empty (search then uses keywords until it is rebuilt, which
takes the time above). Restoring a backup that includes vectors works at once;
one without them only needs the rebuild. Provider vectors are stored the
same way.

## CPU only

The engine is the CPU build on purpose. A GPU adds a driver stack, heavy
start-up and contention with the desktop, and for models this small it does not
pay off. Three things keep the load low: short pieces (about 1,800 bytes) in a
small window, two threads by default, and low process priority. Raise threads
on the settings page if you want indexing faster.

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

## The settings page

Settings > System > Search index (`GET/PUT /api/embeddings`) shows the on/off
switch, the model and vector size, the model file with a Download button (the
host is shown first; nothing is fetched until it is pressed), the progress,
rate and time left, failures, and the actions Pause or Resume, Clear and Retry failed.
Changing the model or vector size asks for confirmation, because it clears the
vectors and rebuilds them. The Embedding provider card holds the inference
option (provider and model lists, Test, consent box and confirm dialog;
`GET /api/embeddings/providers`, `GET /api/embeddings/providers/{id}/models`). The page is part of the core and is not reachable by
plugins.

The Index card first shows the aggregate piece counts (stored, embedded,
waiting, skipped, failed), the chat extraction rows and the mail backfill row.
Under "Pieces by source" it then lists every embedding source with its own
counts — built-in help files, Library files, received mail, chat messages,
worker results, memory and plugin records — each as embedded of total, plus
waiting and failed when nonzero, so a source such as the bundled help center is
visible on its own instead of only inside the aggregate counts. The API sends
those as `pieces_by_kind`, one entry per content kind, sorted by kind.

## Upgrading

Schema v44 moves existing installs to the new engine (installs still at the old
default of 4 threads move to 2), drops the old remote-provider and hardware settings, clears all
vectors and queues every chunk again, so the index is rebuilt once. The old
remote API key is deleted at start-up. Keyword search works meanwhile. Schema v45 then replaces any retired model with
the default and re-indexes once more (a setup that uses an inference provider
keeps its vectors). Schema v46 gives each piece its own vector (a piece number in
`content_vectors`) and re-indexes local setups once more, so long chunks are
fully covered.

## Why not other models

Granite 311M multilingual is left out: its tokenizer is derived from Gemma and
IBM notes the Gemma terms apply to it. Qwen3 0.6B and Jina v5 small are about
4 to 7 times larger than the default and too slow on a CPU; Jina is also
non-commercial (CC-BY-NC-4.0).
