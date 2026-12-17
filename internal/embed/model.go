// Package embed is Falco's local embedding layer. It turns content chunks into
// vectors on this machine, in the background, so search can match meaning as
// well as words. By default nothing here sends text to another service: the
// model runs in a supervised local process (see server.go) and the vectors
// stay in the database. The one exception is the optional remote provider
// (remote.go), which is off unless the user consents. Plugins never see any of it; the content store is the only
// door. This file describes the models Falco can run.
package embed

import (
	"fmt"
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
	// ContextTokens is the longest text the model reads in one go.
	ContextTokens int
	// MemoryMB is a rough figure for the memory use while running.
	MemoryMB int
}

// models is the catalogue. Add an entry here (with its pinned hash) to offer
// another model; nothing else in Falco depends on a model id.
var models = []Model{{
	ID:      "embeddinggemma-2-q8",
	Name:    "EmbeddingGemma 2 (Q8)",
	Licence: "Apache-2.0",
	File:    "embeddinggemma-2-Q8_0.gguf",
	URL:     "https://huggingface.co/ggml-org/embeddinggemma-2-GGUF/resolve/main/embeddinggemma-2-Q8_0.gguf",
	SHA256:  "2188ac1deca4b77dffefd603c2776a9d76d9d74ec01841392982ebb840b09135",
	Bytes:   309_855_456,
	// 768 is the full size; the model card lists 512, 256 and 128 as supported cuts.
	Dims:          []int{768, 512, 256, 128},
	ContextTokens: 8192,
	MemoryMB:      480,
}}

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

// Prepare builds the exact text the model reads, following the model card:
// a question gets the search-query prefix and a passage gets its title (or
// "none") and the text. Line breaks and the field separator are removed from
// the title so it cannot imitate the prefix structure.
func (m Model) Prepare(kind Kind, title, text string) string {
	if kind == Query {
		return "task: search result | query: " + text
	}
	title = strings.Join(strings.Fields(strings.ReplaceAll(title, "|", " ")), " ")
	if len(title) > maxTitleBytes {
		title = cutUTF8(title, maxTitleBytes)
	}
	if title == "" {
		title = "none"
	}
	return fmt.Sprintf("title: %s | text: %s", title, text)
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
