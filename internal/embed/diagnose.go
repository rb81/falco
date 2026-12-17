// This file explains why the engine program could not be started. On Linux the
// error "no such file or directory" for a file that exists means the program's
// loader or one of its shared libraries is missing, which is common on small
// or musl-based images (such as Alpine). Reading the program's ELF headers lets
// Falco name what is missing instead of showing that puzzling error.
package embed

import (
	"debug/elf"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// systemLibDirs are the places the system loader looks for shared libraries.
func systemLibDirs() []string {
	triplet := map[string]string{"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}[runtime.GOARCH]
	dirs := []string{"/lib64", "/usr/lib64", "/lib", "/usr/lib", "/usr/local/lib"}
	if triplet != "" {
		dirs = append(dirs, "/lib/"+triplet, "/usr/lib/"+triplet)
	}
	return dirs
}

// explainStartFailure turns a "file not found" start error into a sentence that
// says what is missing. It returns "" when it finds nothing to report.
func explainStartFailure(binary string) string {
	fi, err := os.Stat(binary)
	if err != nil || !fi.Mode().IsRegular() {
		return "the engine program is not at " + binary + "; download it again on the Search index page"
	}
	f, err := elf.Open(binary)
	if err != nil {
		return "the engine program is not a program this system can run (" + err.Error() + ")"
	}
	defer f.Close()
	if sec := f.Section(".interp"); sec != nil {
		if data, err := sec.Data(); err == nil {
			loader := strings.TrimRight(string(data), "\x00")
			if _, err := os.Stat(loader); err != nil {
				return "this system has no " + loader + ", the loader programs like this one need. " +
					"It usually means a musl-based image such as Alpine. Use a glibc-based image (Fedora, Debian or Ubuntu), or start Falco with -embed-server pointing at an engine built for this system"
			}
		}
	}
	dir := filepath.Dir(binary)
	missing := map[string]bool{}
	seen := map[string]bool{}
	queue := []*elf.File{f}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		libs, err := cur.ImportedLibraries()
		if err != nil {
			continue
		}
		for _, lib := range libs {
			if seen[lib] {
				continue
			}
			seen[lib] = true
			if next, err := elf.Open(filepath.Join(dir, lib)); err == nil {
				defer next.Close()
				queue = append(queue, next)
				continue
			}
			found := false
			for _, d := range systemLibDirs() {
				if _, err := os.Stat(filepath.Join(d, lib)); err == nil {
					found = true
					break
				}
			}
			if !found {
				missing[lib] = true
			}
		}
	}
	if len(missing) == 0 {
		return ""
	}
	names := make([]string, 0, len(missing))
	for n := range missing {
		names = append(names, n)
	}
	sort.Strings(names)
	return fmt.Sprintf("the engine needs shared libraries this system does not have: %s. Install the packages that provide them (for example libgomp, libstdc++, openssl and zlib)", strings.Join(names, ", "))
}
