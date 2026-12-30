// This file builds the generated metadata files: plugin.yaml for one
// published version and index.yaml for the whole registry. The format types
// live in internal/pluginstore, shared with the client that reads them.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"sort"

	"falco/internal/pluginstore"
	"falco/internal/pluginmeta"
	"falco/internal/pluginpkg"
)

// pluginYAML builds the VersionFile of a freshly built candidate and returns
// it with its marshaled form. Digest is the SHA-256 of plugin.js, the same
// digest the Falco store pins; ZipSHA256 covers the whole package.
func pluginYAML(meta *pluginmeta.Metadata, pkg *pluginpkg.Package, zipData []byte, files map[string][]byte) (pluginstore.VersionFile, []byte, error) {
	zipSum := sha256.Sum256(zipData)
	vf := pluginstore.VersionFile{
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
		vf.Files = append(vf.Files, pluginstore.FileInfo{Name: name, Size: len(files[name]), SHA256: hex.EncodeToString(sum[:])})
	}
	data, err := marshalYAML(vf)
	if err != nil {
		return pluginstore.VersionFile{}, nil, err
	}
	return vf, data, nil
}

// indexEntry builds the index row of one plugin from its published versions:
// the plugin-level facts come from the latest version, and every version is
// listed with its hashes and download URL.
func indexEntry(id string, versions map[string]*versionEntry) pluginstore.IndexPlugin {
	ordered := orderedVersions(versions)
	latest := ordered[len(ordered)-1].meta
	p := pluginstore.IndexPlugin{
		ID: id, Name: latest.Name, Adapter: latest.Adapter, Purpose: latest.Purpose,
		Author: latest.Author, AuthorURL: latest.AuthorURL, Repo: latest.Repo,
		Licence: latest.Licence, Latest: latest.Version,
	}
	for _, v := range ordered {
		p.Versions = append(p.Versions, pluginstore.IndexVersion{
			Version: v.meta.Version, Published: v.meta.Published, Digest: v.meta.Digest,
			ZipSHA256: v.meta.ZipSHA256, Size: v.meta.Size,
			URL: path.Join("plugins", id, "versions", v.meta.Version, "plugin.zip"),
		})
	}
	return p
}

// marshalYAML encodes v with the shared format marshaler and prepends the
// generated-file header.
func marshalYAML(v any) ([]byte, error) {
	data, err := pluginstore.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append([]byte(generatedHeader), data...), nil
}
