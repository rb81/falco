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
	ID:      "granite-embedding-97m-multilingual-r2-q8",
	Name:    "Granite Embedding 97M Multilingual R2 (Q8)",
	Licence: "Apache-2.0",
	File:    "granite-embedding-97m-multilingual-r2-Q8_0.gguf",
	URL:     "https://huggingface.co/terminela/granite-embedding-97m-multilingual-r2-GGUF/resolve/main/granite-embedding-97m-multilingual-r2-Q8_0.gguf",
	SHA256:  "2f842d092d6916e0bdbd47a83100972518a77c3b6474a037363071f74af2cb99",
	Bytes:   115_061_088,
	// The model has one size; none of these models lists shorter cuts.
	Dims:          []int{384},
	DefaultDims:   384,
	ContextTokens: 32768,
	MemoryMB:      250,
	Pooling:       "cls",
	Note:          "Very light and fast. One model for 52 languages. Recommended.",
}, {
	ID:            "granite-embedding-small-english-r2-q8",
	Name:          "Granite Embedding Small English R2 (Q8)",
	Licence:       "Apache-2.0",
	File:          "granite-embedding-small-english-r2.Q8_0.gguf",
	URL:           "https://huggingface.co/mradermacher/granite-embedding-small-english-r2-GGUF/resolve/main/granite-embedding-small-english-r2.Q8_0.gguf",
	SHA256:        "d4b41f5d7db712806722103a1c6aba2f0fe99f77740501d6f313c8240641f145",
	Bytes:         52_445_632,
	Dims:          []int{384},
	DefaultDims:   384,
	ContextTokens: 8192,
	MemoryMB:      150,
	Pooling:       "cls",
	Note:          "The fastest option. English only.",
}, {
	ID:            "granite-embedding-english-r2-q8",
	Name:          "Granite Embedding English R2 (Q8)",
	Licence:       "Apache-2.0",
	File:          "granite-embedding-english-r2.Q8_0.gguf",
	URL:           "https://huggingface.co/mradermacher/granite-embedding-english-r2-GGUF/resolve/main/granite-embedding-english-r2.Q8_0.gguf",
	SHA256:        "373ac6269efc6d96993a482d0d8c739e66d28551e5e2d57e56810242f8ba1d6f",
	Bytes:         160_208_704,
	Dims:          []int{768},
	DefaultDims:   768,
	ContextTokens: 8192,
	MemoryMB:      300,
	Pooling:       "cls",
	Note:          "More accurate than the small one, still light. English only.",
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
