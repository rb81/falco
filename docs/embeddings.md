<!-- Describes the local embedding layer: what runs, what is checked, how the queue works and how to set it up. -->
# Embeddings

Embeddings let search match meaning as well as words. They are a core feature,
not a plugin: plugins never see them. Every chunk saved in the
[content store](content.md) is queued, embedded in the background and stored as
a vector. Keyword search works without them and is used whenever they are off
or not ready.

**Privacy.** Embeddings run on this machine. No text is sent to any other
service. The only network use is an optional, user-started download of the
model file itself.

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

Changing the model or the vector size clears all vectors and queues every chunk
again in one transaction (a rebuild). Changing threads or turning embeddings
on or off does not. **Clear** (after a confirmation) deletes all vectors and starts indexing again,
resuming a paused index; if embeddings are off, it only deletes. **Retry failed** queues failed chunks again.
A change made while a batch is being embedded cannot leak old vectors in: each
batch carries the settings generation it started under and is dropped if that
has moved.

`Service.Status` reports counts, the engine state, whether the model file is
ready, download progress, speed over the last two minutes and an estimate of
the time left.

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

## Speed

Measured with this model on one host: about 1.7 chunks per second on 2 cores and
3.3 on 4 (1000-character chunks), roughly linear in cores. 10,000 chunks take
about 1.6 hours on 2 cores. Plan for the first full index to take time; new
content is embedded newest first.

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

The agent's `search_results` tool uses it (results only for now) and reports the
`Mode`. `SearchMode` takes a mode: `auto` (the default: meaning only when it is
ready, else keywords), `keyword` (never runs the engine; best for exact names
and codes), `meaning`, or `hybrid` (both, merged by reciprocal rank; what
`Search` does). Embedding runs on this machine and costs no model tokens; the
token cost is the excerpts returned. The settings page and the changes that start a re-index are described
below.

## The settings page

Settings > System > Search index (`GET/PUT /api/embeddings`) shows the on/off
switch, the model and vector size, the model file with a Download button (the
host is shown first; nothing is fetched until it is pressed), the progress,
rate and time left, failures, and the actions Pause or Resume, Clear and Retry failed.
Changing the model or vector size asks for confirmation, because it clears the
vectors and rebuilds them. The page is part of the core and is not reachable by
plugins.

## Not here yet

The plugin record store (content versus private data fields) is the next step.
