// Package pluginstore is the client for the official plugin store: it holds
// the shared listing format (index.yaml and plugin.yaml, also written by
// cmd/mkregistry), keeps the store's opt-in state and terms acceptance, and
// fetches and caches the registry listing over bounded HTTPS. The store is
// off by default and the app works fully without it. See docs/plugin-store.md
// and docs/plugin-registry.md.
package pluginstore

import (
	"fmt"

	yaml "go.yaml.in/yaml/v3"
)

// FileInfo is one packaged file with its size and SHA-256, as recorded in
// plugin.yaml and verified on every build and download.
type FileInfo struct {
	Name   string `yaml:"name"`
	Size   int    `yaml:"size"`
	SHA256 string `yaml:"sha256"`
}

// VersionFile is the generated plugin.yaml of one published version. It is
// the per-version source of truth the index is built from, so it carries
// everything the client needs to verify a download.
type VersionFile struct {
	ID        string     `yaml:"id"`
	Name      string     `yaml:"name"`
	Version   string     `yaml:"version"`
	Adapter   string     `yaml:"adapter"`
	Purpose   string     `yaml:"purpose"`
	Author    string     `yaml:"author"`
	AuthorURL string     `yaml:"author_url"`
	Repo      string     `yaml:"repo"`
	Licence   string     `yaml:"licence"`
	Published string     `yaml:"published"`
	Digest    string     `yaml:"digest"`
	ZipSHA256 string     `yaml:"zip_sha256"`
	Size      int        `yaml:"size"`
	Files     []FileInfo `yaml:"files"`
}

// Index is the generated index.yaml at the registry root: the listing the
// client fetches to show the store.
type Index struct {
	Plugins []IndexPlugin `yaml:"plugins" json:"plugins"`
}

// IndexPlugin is one plugin in the index, with every published version.
type IndexPlugin struct {
	ID        string         `yaml:"id" json:"id"`
	Name      string         `yaml:"name" json:"name"`
	Adapter   string         `yaml:"adapter" json:"adapter"`
	Purpose   string         `yaml:"purpose" json:"purpose"`
	Author    string         `yaml:"author" json:"author"`
	AuthorURL string         `yaml:"author_url" json:"author_url"`
	Repo      string         `yaml:"repo" json:"repo"`
	Licence   string         `yaml:"licence" json:"licence"`
	Latest    string         `yaml:"latest" json:"latest"`
	Versions  []IndexVersion `yaml:"versions" json:"versions"`
}

// IndexVersion is one published version in the index. URL is relative to the
// registry base URL, so the same index works from any host.
type IndexVersion struct {
	Version   string `yaml:"version" json:"version"`
	Published string `yaml:"published" json:"published"`
	Digest    string `yaml:"digest" json:"digest"`
	ZipSHA256 string `yaml:"zip_sha256" json:"zip_sha256"`
	Size      int    `yaml:"size" json:"size"`
	URL       string `yaml:"url" json:"url"`
}

// ParseIndex decodes a registry index.yaml. Unknown fields are ignored so an
// older client keeps working when the format grows.
func ParseIndex(data []byte) (*Index, error) {
	var idx Index
	if err := yaml.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("pluginstore: parse index: %w", err)
	}
	return &idx, nil
}

// ParseVersionFile decodes a generated plugin.yaml.
func ParseVersionFile(data []byte) (*VersionFile, error) {
	var vf VersionFile
	if err := yaml.Unmarshal(data, &vf); err != nil {
		return nil, fmt.Errorf("pluginstore: parse plugin.yaml: %w", err)
	}
	return &vf, nil
}

// Marshal encodes a listing value as YAML. Callers that write files add their
// own generated-file header in front of the result.
func Marshal(v any) ([]byte, error) {
	data, err := yaml.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("pluginstore: encode listing: %w", err)
	}
	return data, nil
}
