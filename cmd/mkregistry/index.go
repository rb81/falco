// This file defines the generated metadata files: plugin.yaml for one
// published version and index.yaml for the whole registry, plus the YAML
// helpers that read and write them.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"sort"

	"falco/internal/pluginmeta"
	"falco/internal/pluginpkg"
	yaml "go.yaml.in/yaml/v3"
)

// fileInfo is one packaged file with its size and SHA-256, as recorded in
// plugin.yaml and verified on every build.
type fileInfo struct {
	Name   string `yaml:"name"`
	Size   int    `yaml:"size"`
	SHA256 string `yaml:"sha256"`
}

// versionFile is the generated plugin.yaml of one published version. It is
// the per-version source of truth the index is built from, so it carries
// everything the client needs to verify a download.
type versionFile struct {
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
	Files     []fileInfo `yaml:"files"`
}

// indexFile is the generated index.yaml at the registry root: the listing
// the Falco client fetches to show the store.
type indexFile struct {
	Plugins []indexPlugin `yaml:"plugins"`
}

// indexPlugin is one plugin in the index, with every published version.
type indexPlugin struct {
	ID        string         `yaml:"id"`
	Name      string         `yaml:"name"`
	Adapter   string         `yaml:"adapter"`
	Purpose   string         `yaml:"purpose"`
	Author    string         `yaml:"author"`
	AuthorURL string         `yaml:"author_url"`
	Repo      string         `yaml:"repo"`
	Licence   string         `yaml:"licence"`
	Latest    string         `yaml:"latest"`
	Versions  []indexVersion `yaml:"versions"`
}

// indexVersion is one published version in the index. URL is relative to the
// registry base URL, so the same index works from any host.
type indexVersion struct {
	Version   string `yaml:"version"`
	Published string `yaml:"published"`
	Digest    string `yaml:"digest"`
	ZipSHA256 string `yaml:"zip_sha256"`
	Size      int    `yaml:"size"`
	URL       string `yaml:"url"`
}

// pluginYAML builds the versionFile of a freshly built candidate and returns
// it with its marshaled form. Digest is the SHA-256 of plugin.js, the same
// digest the Falco store pins; ZipSHA256 covers the whole package.
func pluginYAML(meta *pluginmeta.Metadata, pkg *pluginpkg.Package, zipData []byte, files map[string][]byte) (versionFile, []byte, error) {
	zipSum := sha256.Sum256(zipData)
	vf := versionFile{
		ID: meta.ID, Name: meta.Name, Version: meta.Version, Adapter: meta.Adapter,
		Purpose: meta.Purpose, Author: meta.Author, AuthorURL: meta.AuthorURL,
		Repo: meta.Repo, Licence: meta.Licence, Published: meta.Published,
		Digest:    hex.EncodeToString(pkg.Digest[:]),
		ZipSHA256: hex.EncodeToString(zipSum[:]),
		Size:      len(zipData),
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sum := sha256.Sum256(files[name])
		vf.Files = append(vf.Files, fileInfo{Name: name, Size: len(files[name]), SHA256: hex.EncodeToString(sum[:])})
	}
	data, err := marshalYAML(vf)
	if err != nil {
		return versionFile{}, nil, err
	}
	return vf, data, nil
}

// indexEntry builds the index row of one plugin from its published versions:
// the plugin-level facts come from the latest version, and every version is
// listed with its hashes and download URL.
func indexEntry(id string, versions map[string]*versionEntry) indexPlugin {
	ordered := orderedVersions(versions)
	latest := ordered[len(ordered)-1].meta
	p := indexPlugin{
		ID: id, Name: latest.Name, Adapter: latest.Adapter, Purpose: latest.Purpose,
		Author: latest.Author, AuthorURL: latest.AuthorURL, Repo: latest.Repo,
		Licence: latest.Licence, Latest: latest.Version,
	}
	for _, v := range ordered {
		p.Versions = append(p.Versions, indexVersion{
			Version: v.meta.Version, Published: v.meta.Published, Digest: v.meta.Digest,
			ZipSHA256: v.meta.ZipSHA256, Size: v.meta.Size,
			URL: path.Join("plugins", id, "versions", v.meta.Version, "plugin.zip"),
		})
	}
	return p
}

// marshalYAML encodes v and prepends the generated-file header.
func marshalYAML(v any) ([]byte, error) {
	data, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append([]byte(generatedHeader), data...), nil
}

// unmarshalYAML decodes a generated YAML file, ignoring its header comment.
func unmarshalYAML(data []byte, v any) error {
	return yaml.Unmarshal(data, v)
}
