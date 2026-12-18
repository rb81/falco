// Package embed is Falco's local embedding layer. It turns content chunks into
// vectors on this machine, in the background, so search can match meaning as
// well as words. By default nothing here sends text to another service: the
// model runs in a supervised local process (see server.go) and the vectors
// stay in the database. The one exception is an optional inference provider,
// which is off unless the user consents. Plugins never see any of it; the
// content store is the only door. This file describes the models Falco can run.
package embed

import (
	"net/url"
	"strings"
)

// Kind says what a text is for. The model is trained to expect a different
// short prefix for a search question than for a stored passage.
type Kind int

const (
	// Document is a stored chunk that may be found later.
	Document Kind = iota
	// Query is a search question.
	Query
)

// Model describes one embedding model Falco knows how to run. The hash and
// size pin the exact file: a file that differs is never loaded.
type Model struct {
	ID      string
	Name    string
	Licence string
	// File is the file name inside the model folder.
	File string
	// URL is where the file can be downloaded on request. It is a fixed public
	// address for the model weights; no user text is ever sent to it.
	URL    string
	SHA256 string
	Bytes  int64
	// Dims lists the vector sizes the model supports; the first is the full size.
	// Shorter sizes are the same vector cut and scaled to length one.
	Dims []int
	// DefaultDims is the size stored unless the user asks otherwise.
	DefaultDims int
	// ContextTokens is the longest text the model reads in one go.
	ContextTokens int
	// MemoryMB is a rough figure for the memory use while running.
	MemoryMB int
	// Pooling is how the engine turns token vectors into one: "last", "cls" or "mean".
	Pooling string
	// QueryPrefix and DocPrefix are the short texts the model was trained to
	// expect before a search question and before a stored passage.
	QueryPrefix, DocPrefix string
	// Note is a short remark shown to the user, such as a licence limit.
	Note string
}

// models is the catalogue. Add an entry here (with its pinned hash) to offer
// another model; nothing else in Falco depends on a model id. The first entry
// is the default.
var models = []Model{{
	ID:      "qwen3-embedding-0.6b-q8",
	Name:    "Qwen3 Embedding 0.6B (Q8)",
	Licence: "Apache-2.0",
	File:    "Qwen3-Embedding-0.6B-Q8_0.gguf",
	URL:     "https://huggingface.co/Qwen/Qwen3-Embedding-0.6B-GGUF/resolve/main/Qwen3-Embedding-0.6B-Q8_0.gguf",
	SHA256:  "06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439",
	Bytes:   639_150_592,
	// 1024 is the full size; the model card lists the others as supported cuts.
	Dims:          []int{1024, 768, 512, 256, 128},
	DefaultDims:   768,
	ContextTokens: 32768,
	MemoryMB:      700,
	Pooling:       "last",
	QueryPrefix:   "Instruct: Given a search query, retrieve relevant passages that answer the query\nQuery:",
	Note:          "Good all-round choice for English and many other languages.",
}, {
	ID:            "jina-embeddings-v5-text-small-q8",
	Name:          "Jina Embeddings v5 Text Small (Q8)",
	Licence:       "CC-BY-NC-4.0",
	File:          "v5-small-retrieval-Q8_0.gguf",
	URL:           "https://huggingface.co/jinaai/jina-embeddings-v5-text-small-retrieval-GGUF/resolve/main/v5-small-retrieval-Q8_0.gguf",
	SHA256:        "b759677362414e664160ffb017fbc74c300feaa4ad4085f69f2cc1bfa12ccb71",
	Bytes:         639_447_424,
	Dims:          []int{1024, 768, 512, 256, 128},
	DefaultDims:   768,
	ContextTokens: 40960,
	MemoryMB:      700,
	Pooling:       "last",
	QueryPrefix:   "Query: ",
	DocPrefix:     "Document: ",
	Note:          "Strong retrieval quality. Non-commercial licence: not for commercial use.",
}, {
	ID:            "granite-embedding-311m-multilingual-r2-q8",
	Name:          "Granite Embedding 311M Multilingual R2 (Q8)",
	Licence:       "Apache-2.0",
	File:          "granite-embedding-311M-multilingual-r2-Q8_0.gguf",
	URL:           "https://huggingface.co/mykor/granite-embedding-311m-multilingual-r2-GGUF/resolve/main/granite-embedding-311M-multilingual-r2-Q8_0.gguf",
	SHA256:        "960116d274ff796e65713a984c4d3de52999795512c64a02bb162e231fa1f3f8",
	Bytes:         347_018_080,
	Dims:          []int{768, 512, 384, 256, 128},
	DefaultDims:   768,
	ContextTokens: 8192,
	MemoryMB:      450,
	Pooling:       "cls",
	Note:          "Smaller and lighter, built for many languages.",
}}

// DefaultModelID is the model used when the user has not chosen another.
func DefaultModelID() string { return models[0].ID }

// Models returns the catalogue.
func Models() []Model { return append([]Model(nil), models...) }

// Lookup finds a model by id.
func Lookup(id string) (Model, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// ValidDims reports whether dims is a size this model supports.
func (m Model) ValidDims(dims int) bool {
	for _, d := range m.Dims {
		if d == dims {
			return true
		}
	}
	return false
}

// maxTitleBytes keeps a document title short enough to leave room for text.
const maxTitleBytes = 120

// Prepare builds the exact text the model reads: a question gets the model's
// query prefix, a passage gets its document prefix, then its title and text.
// Line breaks in the title are flattened so it stays one short line.
func (m Model) Prepare(kind Kind, title, text string) string {
	if kind == Query {
		return m.QueryPrefix + text
	}
	title = strings.Join(strings.Fields(title), " ")
	if len(title) > maxTitleBytes {
		title = cutUTF8(title, maxTitleBytes)
	}
	if title != "" {
		text = title + "\n\n" + text
	}
	return m.DocPrefix + text
}

// cutUTF8 shortens s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// Host is the one host the model file is downloaded from, shown to the user
// before they approve the download.
func (m Model) Host() string { return hostOf(m.URL) }

// hostOf returns the host of an address, or "" when it cannot be read.
func hostOf(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Host
}

// Host is the host the engine archive is downloaded from.
func (r Runtime) Host() string { return hostOf(r.URL) }
