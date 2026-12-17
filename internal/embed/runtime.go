// This file installs the embedding engine (llama.cpp's llama-server) so nobody
// has to build it. Falco downloads the official prebuilt Vulkan release for
// this machine from the project's GitHub releases. It holds the CPU code for
// every common processor and, when a GPU with a Vulkan driver is visible, can
// use that instead (see accel.go); with no GPU it simply runs on the CPU. checks its pinned size and
// SHA-256, and unpacks only the files the engine needs into the data folder.
// The pinned tag is built from the same source commit the engine was tested
// with. An operator can still point Falco at their own binary (see
// ConfigureRuntime); then nothing is downloaded for the engine. Only Linux on
// x86-64 and ARM64 has a prebuilt release here.
package embed

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Runtime is one pinned engine release for one platform.
type Runtime struct {
	// Tag is the name of the install folder: the llama.cpp release tag and the build kind.
	Tag    string
	URL    string
	Bytes  int64
	SHA256 string
}

// runtimeTag is the pinned release. Its build comes from llama.cpp commit 7b923e60.
const runtimeTag = "b13368"

// runtimes lists the pinned archives by GOARCH (Linux only).
var runtimes = map[string]Runtime{
	"amd64": {Tag: runtimeTag + "-vulkan", Bytes: 29003767, SHA256: "cf3808175fe69d93f2b5283a9585638603cb61a7b4e6bb7e03fc2f8994ebddd5",
		URL: "https://github.com/ggml-org/llama.cpp/releases/download/" + runtimeTag + "/llama-" + runtimeTag + "-bin-ubuntu-vulkan-x64.tar.gz"},
	"arm64": {Tag: runtimeTag + "-vulkan", Bytes: 24392530, SHA256: "fc115b1915440b027e787cbeb323afca71c79f461ac3e264f0df744b0c4f31be",
		URL: "https://github.com/ggml-org/llama.cpp/releases/download/" + runtimeTag + "/llama-" + runtimeTag + "-bin-ubuntu-vulkan-arm64.tar.gz"},
}

// Limits on what an archive may unpack to, so a bad archive cannot fill the disk.
const (
	maxRuntimeFile  = 256 << 20
	maxRuntimeTotal = 512 << 20
)

// runtimeFile matches the only names that are unpacked: the server, its
// licence and its shared libraries. Everything else in the archive is skipped.
var runtimeFile = regexp.MustCompile(`^(llama-server|LICENSE|lib[A-Za-z0-9_+-]+\.so(\.[0-9]+)*)$`)

// Runtime returns the pinned release for this machine, if there is one.
func (s *Service) Runtime() (Runtime, bool) {
	if runtime.GOOS != "linux" {
		return Runtime{}, false
	}
	rt, ok := runtimes[runtime.GOARCH]
	return rt, ok
}

// ConfigureRuntime says where the engine is installed (root) and, optionally,
// an operator's own binary that replaces the download.
func (s *Service) ConfigureRuntime(root, override string) {
	s.rtRoot, s.rtOverride = root, override
}

// BinaryPath is the engine binary Falco runs: the operator's or the installed one.
func (s *Service) BinaryPath() string {
	if s.rtOverride != "" {
		return s.rtOverride
	}
	return InstalledBinary(s.rtRoot)
}

// InstalledBinary is where the downloaded engine lives under root, or "" when
// no prebuilt release exists for this machine.
func InstalledBinary(root string) string {
	rt, ok := runtimes[runtime.GOARCH]
	if !ok || runtime.GOOS != "linux" || root == "" {
		return ""
	}
	return filepath.Join(root, rt.Tag, "llama-server")
}

// EngineReady reports whether the engine binary is in place.
func (s *Service) EngineReady() bool {
	if s.rtRoot == "" && s.rtOverride == "" {
		return true // the engine is supplied some other way (for example in tests)
	}
	p := s.BinaryPath()
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// NeedsEngine reports whether a download would fetch the engine.
func (s *Service) NeedsEngine() bool {
	_, ok := s.Runtime()
	return s.rtOverride == "" && ok && s.rtRoot != "" && !s.EngineReady()
}

// EngineSupported reports whether this machine can have an engine: either an
// operator binary is set or a prebuilt release exists for it.
func (s *Service) EngineSupported() bool {
	_, ok := s.Runtime()
	return s.rtOverride != "" || ok
}

// installRuntime downloads the pinned archive, checks it and unpacks it into
// a new folder that is moved into place only when complete.
func (s *Service) installRuntime(ctx context.Context) error {
	rt, ok := s.Runtime()
	if !ok || s.rtRoot == "" {
		return errors.New("no prebuilt engine exists for this machine; set the engine binary instead")
	}
	if err := os.MkdirAll(s.rtRoot, 0o700); err != nil {
		return fmt.Errorf("create engine folder: %w", err)
	}
	archive, err := s.download(ctx, rt.URL, rt.Bytes, rt.SHA256, s.rtRoot)
	if err != nil {
		return fmt.Errorf("download engine: %w", err)
	}
	defer os.Remove(archive)
	tmp, err := os.MkdirTemp(s.rtRoot, ".unpack-*")
	if err != nil {
		return fmt.Errorf("create engine folder: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := unpackRuntime(archive, tmp); err != nil {
		return fmt.Errorf("unpack engine: %w", err)
	}
	final := filepath.Join(s.rtRoot, rt.Tag)
	if err := os.RemoveAll(final); err != nil {
		return err
	}
	return os.Rename(tmp, final)
}

// unpackRuntime extracts the allowed files of a .tar.gz into dir, flattening
// the archive's single top folder. Names are matched against an allow-list, so
// no path from the archive is ever used to write a file; symlinks are kept
// only when they point to another allowed name in the same folder.
func unpackRuntime(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := path.Base(hdr.Name)
		if !runtimeFile.MatchString(name) || strings.Count(path.Clean(hdr.Name), "/") > 1 {
			continue
		}
		dest := filepath.Join(dir, name)
		switch hdr.Typeflag {
		case tar.TypeReg:
			if hdr.Size > maxRuntimeFile || total+hdr.Size > maxRuntimeTotal {
				return errors.New("archive is larger than expected")
			}
			total += hdr.Size
			mode := os.FileMode(0o644)
			if name == "llama-server" {
				mode = 0o755
			}
			out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(out, io.LimitReader(tr, hdr.Size))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
		case tar.TypeSymlink:
			if hdr.Linkname != path.Base(hdr.Linkname) || !runtimeFile.MatchString(hdr.Linkname) {
				continue
			}
			if err := os.Symlink(hdr.Linkname, dest); err != nil {
				return err
			}
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "llama-server")); err != nil || !fi.Mode().IsRegular() {
		return errors.New("the archive has no llama-server")
	}
	return nil
}

// ManagesEngine reports whether Falco itself installs the engine, as opposed
// to an operator binary being set.
func (s *Service) ManagesEngine() bool {
	_, ok := s.Runtime()
	return ok && s.rtOverride == "" && s.rtRoot != ""
}
