//go:build linux

// These tests exercise managed roots, limits, and hostile filesystem entries.
package managedfiles

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"
)

// TestFileVersionChecksBoundedRegularFiles verifies the single-pass listing hash.
func TestFileVersionChecksBoundedRegularFiles(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	data := []byte("versioned")
	if err := s.CreateFile(id, "file", data); err != nil {
		t.Fatal(err)
	}
	version, size, err := s.FileVersion(id, "file")
	digest := sha256.Sum256(data)
	if err != nil || size != int64(len(data)) || version != hex.EncodeToString(digest[:]) {
		t.Fatalf("file version = %q %d %v", version, size, err)
	}
	if _, _, err := s.FileVersion(id, "../file"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("traversal: %v", err)
	}
	if err := os.Symlink("file", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FileVersion(id, "link"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "large"), make([]byte, 17), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FileVersion(id, "large"); !errors.Is(err, ErrLimit) {
		t.Fatalf("oversized: %v", err)
	}
}

// TestCleanupRootResumesAndPreservesOtherRoots checks bounded, explicit deletion.
func TestCleanupRootResumesAndPreservesOtherRoots(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	other, err := s.CreateRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(other, "keep", []byte("safe")); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(id, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(id, "a/b"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(id, "a/b/data", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoot(id); !errors.Is(err, ErrConflict) {
		t.Fatalf("nonempty root: %v", err)
	}
	for _, limit := range []int{0, -1, MaxCleanupEntries + 1} {
		if n, done, err := s.CleanupRoot(id, limit); n != 0 || done || !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid limit %d: %d %v %v", limit, n, done, err)
		}
	}
	n, done, err := s.CleanupRoot(id, 1)
	if err != nil || done || n != 1 {
		t.Fatalf("first cleanup: %d %v %v", n, done, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(filepath.Dir(filepath.Dir(root)), Limits{16, 64, 128})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	total := n
	for {
		n, done, err := s.CleanupRoot(id, 1)
		if err != nil || n > 1 {
			t.Fatalf("cleanup: %d %v %v", n, done, err)
		}
		total += n
		if done {
			break
		}
	}
	if total != 3 {
		t.Fatalf("removed %d entries, want 3", total)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("cleanup removed root: %v", err)
	}
	if err := s.RemoveRoot(id); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoot(id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second removal: %v", err)
	}
	if data, err := s.ReadFile(other, "keep"); err != nil || string(data) != "safe" {
		t.Fatalf("other root: %q %v", data, err)
	}
}

// TestCleanupRootRejectsSubstitutedRoots checks root validation and confinement.
func TestCleanupRootRejectsSubstitutedRoots(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	if _, _, err := s.CleanupRoot("../outside", 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid root: %v", err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep")
	if err := os.WriteFile(sentinel, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, root+"-saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CleanupRoot(id, 1); !errors.Is(err, ErrUnsafe) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("substituted root cleanup: %v", err)
	}
	if err := s.RemoveRoot(id); !errors.Is(err, ErrUnsafe) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("substituted root removal: %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "safe" {
		t.Fatalf("outside data: %q %v", data, err)
	}
}

// TestCleanupRootRejectsExcessDepth refuses a tree outside the path limits.
func TestCleanupRootRejectsExcessDepth(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	dir := root
	for i := 0; i <= maxDepth; i++ {
		dir = filepath.Join(dir, "d")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if n, done, err := s.CleanupRoot(id, 1); n != 0 || done || !errors.Is(err, ErrUnsafe) {
		t.Fatalf("deep tree: %d %v %v", n, done, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("deep tree changed: %v", err)
	}
}

// TestCleanupRootDoesNotFollowRacingSymlinks checks confinement during replacement.
func TestCleanupRootDoesNotFollowRacingSymlinks(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep")
	if err := os.WriteFile(sentinel, []byte("safe"), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			link := filepath.Join(root, "candidate")
			if os.Symlink(outside, link) == nil {
				_ = os.Remove(link)
			}
		}
	}()
	for i := 0; i < 500; i++ {
		_, _, err := s.CleanupRoot(id, 1)
		if err != nil && !errors.Is(err, ErrUnsafe) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrIO) {
			t.Fatalf("cleanup during replacement: %v", err)
		}
	}
	wg.Wait()
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "safe" {
		t.Fatalf("outside data: %q %v", data, err)
	}
}

// TestCleanupRootRejectsUnsafeEntries preserves unsafe entries and outside data.
func TestCleanupRootRejectsUnsafeEntries(t *testing.T) {
	for _, kind := range []string{"symlink", "hardlink", "fifo"} {
		t.Run(kind, func(t *testing.T) {
			s, id, root := newStore(t, Limits{16, 64, 128})
			outside := filepath.Join(t.TempDir(), "outside")
			if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
				t.Fatal(err)
			}
			unsafe := filepath.Join(root, "unsafe")
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(outside, unsafe)
			case "hardlink":
				err = os.Link(outside, unsafe)
			case "fifo":
				err = unix.Mkfifo(unsafe, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if n, done, err := s.CleanupRoot(id, 10); n != 0 || done || !errors.Is(err, ErrUnsafe) {
				t.Fatalf("unsafe entry: %d %v %v", n, done, err)
			}
			if _, err := os.Lstat(unsafe); err != nil {
				t.Fatalf("unsafe entry removed: %v", err)
			}
			if data, err := os.ReadFile(outside); err != nil || string(data) != "outside" {
				t.Fatalf("outside data: %q %v", data, err)
			}
			if err := os.Remove(unsafe); err != nil {
				t.Fatal(err)
			}
			if n, done, err := s.CleanupRoot(id, 1); n != 0 || !done || err != nil {
				t.Fatalf("retry: %d %v %v", n, done, err)
			}
		})
	}
}

// TestCleanupRootReportsPartialProgress allows a failed cleanup to be resumed.
func TestCleanupRootReportsPartialProgress(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink("missing", link); err != nil {
		t.Fatal(err)
	}
	n, done, err := s.CleanupRoot(id, 10)
	if done || !errors.Is(err, ErrUnsafe) || n < 0 || n > 1 {
		t.Fatalf("partial cleanup: %d %v %v", n, done, err)
	}
	_, statErr := os.Stat(file)
	if (n == 1) != errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("count does not match progress: %d %v", n, statErr)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CleanupRoot(id, 10); err != nil {
		t.Fatal(err)
	}
	if _, done, err := s.CleanupRoot(id, 10); err != nil || !done {
		t.Fatalf("resumed cleanup: %v %v", done, err)
	}
}

// TestCleanupRootSerializesConcurrentCalls avoids repeated or lost removals.
func TestCleanupRootSerializesConcurrentCalls(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 128})
	const count = 40
	for i := 0; i < count; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("file-%02d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	results := make(chan int, 4)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			total := 0
			for {
				n, done, err := s.CleanupRoot(id, 3)
				total += n
				if err != nil {
					errs <- err
					return
				}
				if done {
					results <- total
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Fatal(err)
	}
	total := 0
	for n := range results {
		total += n
	}
	if total != count {
		t.Fatalf("removed %d entries, want %d", total, count)
	}
	if err := s.RemoveRoot(id); err != nil {
		t.Fatal(err)
	}
}

// newStore creates an isolated store for a test.
func newStore(t *testing.T, limits Limits) (*Store, string, string) {
	t.Helper()
	base := t.TempDir()
	s, err := Open(base, limits)
	if errors.Is(err, ErrUnsupported) {
		t.Skip("openat2 is unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	id, err := s.CreateRoot()
	if err != nil {
		t.Fatal(err)
	}
	return s, id, filepath.Join(base, "managed-files", id)
}

// TestFileOperations checks persistence, isolation and non-overwriting creation.
func TestFileOperations(t *testing.T) {
	s, id, path := newStore(t, Limits{FileBytes: 16, RootBytes: 32, GlobalBytes: 64})
	other, err := s.CreateRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(id, "folder"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(id, "folder/note", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(id, "folder/note", []byte("replacement")); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrite: %v", err)
	}
	data, err := s.ReadFile(id, "folder/note")
	if err != nil || string(data) != "hello" {
		t.Fatalf("read: %q, %v", data, err)
	}
	if _, err := s.ReadFile(other, "folder/note"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("isolation: %v", err)
	}
	entries, more, err := s.List(id, "folder", 1)
	if err != nil || more || len(entries) != 1 || entries[0].Name != "note" || entries[0].Size != 5 {
		t.Fatalf("listing: %#v %v %v", entries, more, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(filepath.Dir(path)), Limits{16, 32, 64})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	data, err = reopened.ReadFile(id, "folder/note")
	if err != nil || string(data) != "hello" {
		t.Fatalf("reopened read: %q, %v", data, err)
	}
}

// TestNames rejects paths with traversal or platform-ambiguous components.
func TestNames(t *testing.T) {
	s, id, _ := newStore(t, Limits{16, 32, 64})
	for _, name := range []string{"", ".", "..", "../x", "/x", "a/../x", `a\b`, "C:x", "a//b", "x.", "x ", "a\x00b", strings.Repeat("x", 256), strings.Repeat("a/", 32) + "b"} {
		if err := s.CreateFile(id, name, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := s.ReadFile("../bad", "name"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad root: %v", err)
	}
}

// TestUnsafeEntries rejects links, hard links and FIFOs without opening them.
func TestUnsafeEntries(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 32, 64})
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(id, "link"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("symlink read: %v", err)
	}
	if err := s.CreateFile(id, "new", []byte("x")); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("symlink scan: %v", err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(root, "hard")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(id, "hard"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("hard link: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "hard")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(root, "fifo"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(id, "fifo"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("fifo: %v", err)
	}
	if _, _, err := s.List(id, "", 10); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("fifo listing: %v", err)
	}
}

// TestLimits checks serialized root and global quota enforcement.
func TestLimits(t *testing.T) {
	s, id, _ := newStore(t, Limits{8, 8, 12})
	other, err := s.CreateRoot()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, name := range []string{"one", "two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.CreateFile(id, name, []byte("123456"))
		}()
	}
	wg.Wait()
	close(errs)
	ok, limited := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrLimit):
			limited++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || limited != 1 {
		t.Fatalf("results: %d successes, %d limits", ok, limited)
	}
	if err := s.CreateFile(other, "one", []byte("123456")); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(other, "two", []byte("x")); !errors.Is(err, ErrLimit) {
		t.Fatalf("global limit: %v", err)
	}
	if err := s.CreateFile(other, "large", make([]byte, 9)); !errors.Is(err, ErrLimit) {
		t.Fatalf("file limit: %v", err)
	}
}

// TestRootReplacementAndBounds rejects substituted roots and oversized reads.
func TestRootReplacementAndBounds(t *testing.T) {
	s, id, root := newStore(t, Limits{8, 16, 32})
	if err := os.WriteFile(filepath.Join(root, "large"), []byte("123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(id, "large"); !errors.Is(err, ErrLimit) {
		t.Fatalf("oversized read: %v", err)
	}
	if err := os.Rename(root, root+"-saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(id, "large"); !errors.Is(err, ErrUnsafe) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("replaced root: %v", err)
	}
}

// TestListBound reports when a directory has more entries than requested.
func TestListBound(t *testing.T) {
	s, id, _ := newStore(t, Limits{8, 16, 32})
	for _, name := range []string{"a", "b"} {
		if err := s.CreateFile(id, name, nil); err != nil {
			t.Fatal(err)
		}
	}
	entries, more, err := s.List(id, "", 1)
	if err != nil || len(entries) != 1 || !more {
		t.Fatalf("bounded listing: %#v %v %v", entries, more, err)
	}
}

// TestListPageIsOrderedAndContinuesWithoutRepeatingEntries checks stable bounded paging.
func TestListPageIsOrderedAndContinuesWithoutRepeatingEntries(t *testing.T) {
	s, id, _ := newStore(t, Limits{16, 64, 128})
	for _, name := range []string{"d", "b", "e", "a", "c"} {
		if err := s.CreateFile(id, name, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	after := ""
	for {
		page, more, err := s.ListPage(id, "", after, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range page {
			got = append(got, entry.Name)
			after = entry.Name
		}
		if !more {
			break
		}
	}
	if strings.Join(got, ",") != "a,b,c,d,e" {
		t.Fatalf("ordered pages = %v", got)
	}
}

// TestExclusiveStore prevents concurrent managers from bypassing quota checks.
func TestExclusiveStore(t *testing.T) {
	s, _, root := newStore(t, Limits{8, 16, 32})
	base := filepath.Dir(filepath.Dir(root))
	if _, err := Open(base, Limits{8, 16, 32}); !errors.Is(err, ErrInUse) {
		t.Fatalf("second store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(base, Limits{8, 16, 32})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
}

// TestPages checks versioned ranges, exact EOF and stale continuations.
func TestPages(t *testing.T) {
	s, id, _ := newStore(t, Limits{32, 96, 96})
	if err := s.CreateFile(id, "note", []byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	first, err := s.ReadPage(id, "note", 0, 3, "")
	if err != nil || string(first.Data) != "abc" || first.EOF || first.NextOffset != 3 || len(first.Version) != 64 {
		t.Fatalf("first page: %#v %v", first, err)
	}
	last, err := s.ReadPage(id, "note", first.NextOffset, 3, first.Version)
	if err != nil || string(last.Data) != "def" || !last.EOF || last.NextOffset != 6 || last.Version != first.Version {
		t.Fatalf("last page: %#v %v", last, err)
	}
	end, err := s.ReadPage(id, "note", 6, 3, first.Version)
	if err != nil || len(end.Data) != 0 || !end.EOF {
		t.Fatalf("end page: %#v %v", end, err)
	}
	for _, args := range []struct {
		offset int64
		length int
		token  string
	}{{1, 1, ""}, {0, 0, ""}, {0, maxPage + 1, ""}, {7, 1, first.Version}, {0, 1, "bad"}} {
		if _, err := s.ReadPage(id, "note", args.offset, args.length, args.token); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid page %#v: %v", args, err)
		}
	}
	if err := s.ReplaceFile(id, "note", []byte("ABCDEF"), first.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadPage(id, "note", 3, 3, first.Version); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale continuation: %v", err)
	}
}

// TestAtomicOperations checks version conflicts, moves and explicit deletion.
func TestAtomicOperations(t *testing.T) {
	s, id, _ := newStore(t, Limits{16, 48, 48})
	if err := s.Mkdir(id, "folder"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateFile(id, "file", []byte("original")); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReadPage(id, "file", 0, 16, "")
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Repeat("0", 64)
	if err := s.ReplaceFile(id, "file", []byte("changed"), stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale replace: %v", err)
	}
	if err := s.MoveFile(id, "file", "folder/file", stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale move: %v", err)
	}
	if err := s.DeleteFile(id, "file", stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete: %v", err)
	}
	if err := s.ReplaceFile(id, "file", []byte("changed"), page.Version); err != nil {
		t.Fatal(err)
	}
	page, err = s.ReadPage(id, "file", 0, 16, "")
	if err != nil || string(page.Data) != "changed" {
		t.Fatalf("replaced content: %#v %v", page, err)
	}
	if err := s.CreateFile(id, "folder/file", []byte("existing")); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveFile(id, "file", "folder/file", page.Version); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrite move: %v", err)
	}
	if err := s.MoveFile(id, "file", "folder/moved", page.Version); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDir(id, "folder"); !errors.Is(err, ErrConflict) {
		t.Fatalf("nonempty directory: %v", err)
	}
	if err := s.DeleteFile(id, "folder/moved", page.Version); err != nil {
		t.Fatal(err)
	}
	other, err := s.ReadPage(id, "folder/file", 0, 16, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteFile(id, "folder/file", other.Version); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveDir(id, "folder"); err != nil {
		t.Fatal(err)
	}
}

// TestReplacementQuotaAndRaces checks transient quota and conditional updates.
func TestReplacementQuotaAndRaces(t *testing.T) {
	s, id, _ := newStore(t, Limits{8, 12, 12})
	if err := s.CreateFile(id, "file", []byte("123456")); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReadPage(id, "file", 0, 8, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReplaceFile(id, "file", []byte("1234567"), page.Version); !errors.Is(err, ErrLimit) {
		t.Fatalf("staging quota: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, data := range []string{"abc", "def"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.ReplaceFile(id, "file", []byte(data), page.Version)
		}()
	}
	wg.Wait()
	close(errs)
	ok, conflict := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrConflict):
			conflict++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("conditional replacements: %d successes, %d conflicts", ok, conflict)
	}
}

// TestMutationRejectsUnsafeTargets ensures destructive operations refuse links.
func TestMutationRejectsUnsafeTargets(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 32, 32})
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	version := strings.Repeat("0", 64)
	if err := s.MoveFile(id, "link", "moved", version); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("move link: %v", err)
	}
	if err := s.DeleteFile(id, "link", version); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("delete link: %v", err)
	}
	if err := s.ReplaceFile(id, "link", []byte("x"), version); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("replace link: %v", err)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "outside" {
		t.Fatalf("outside changed: %q %v", data, err)
	}
}

// TestAtomicVisibility ensures readers never observe a partially replaced file.
func TestAtomicVisibility(t *testing.T) {
	s, id, root := newStore(t, Limits{65536, 131072, 131072})
	old := bytes.Repeat([]byte("a"), 65536)
	newData := bytes.Repeat([]byte("b"), 65536)
	if err := s.CreateFile(id, "file", old); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReadPage(id, "file", 0, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			data, err := os.ReadFile(filepath.Join(root, "file"))
			if err != nil {
				done <- err
				return
			}
			if !bytes.Equal(data, old) && !bytes.Equal(data, newData) {
				done <- errors.New("partial file became visible")
				return
			}
		}
	}()
	defer func() {
		close(stop)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for i := 0; i < 20; i++ {
		content := newData
		if i%2 != 0 {
			content = old
		}
		if err := s.ReplaceFile(id, "file", content, page.Version); err != nil {
			t.Fatal(err)
		}
		page, err = s.ReadPage(id, "file", 0, 1, "")
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestMutationSymlinkSwap checks that concurrent link swaps cannot touch outsiders.
func TestMutationSymlinkSwap(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 64, 64})
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "item"), []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "safe"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "safe", "item"), []byte("victim"), 0600); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReadPage(id, "safe/item", 0, 16, "")
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.WriteFile(filepath.Join(root, "safe", "item"), []byte("victim"), 0600)
			_ = os.Rename(filepath.Join(root, "safe"), filepath.Join(root, "entry"))
			_ = os.Rename(filepath.Join(root, "entry"), filepath.Join(root, "safe"))
			_ = os.Symlink(external, filepath.Join(root, "swap"))
			_ = os.Rename(filepath.Join(root, "swap"), filepath.Join(root, "entry"))
			_ = os.Remove(filepath.Join(root, "entry"))
		}
	}()
	for i := 0; i < 100; i++ {
		_ = s.ReplaceFile(id, "entry/item", []byte("changed"), page.Version)
		_ = s.DeleteFile(id, "entry/item", page.Version)
		_ = s.MoveFile(id, "entry/item", "moved", page.Version)
	}
	close(stop)
	<-done
	data, err := os.ReadFile(filepath.Join(external, "item"))
	if err != nil || string(data) != "victim" {
		t.Fatalf("external file changed: %q, %v", data, err)
	}
}

// TestSymlinkSwap ensures a changing directory never exposes external bytes.
func TestSymlinkSwap(t *testing.T) {
	s, id, root := newStore(t, Limits{16, 32, 64})
	external := t.TempDir()
	if err := os.WriteFile(filepath.Join(external, "item"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "safe"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "safe", "item"), []byte("inside"), 0600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Rename(filepath.Join(root, "safe"), filepath.Join(root, "entry"))
			_ = os.Rename(filepath.Join(root, "entry"), filepath.Join(root, "safe"))
			_ = os.Symlink(external, filepath.Join(root, "swap"))
			_ = os.Rename(filepath.Join(root, "swap"), filepath.Join(root, "entry"))
			_ = os.Remove(filepath.Join(root, "entry"))
		}
	}()
	for i := 0; i < 500; i++ {
		data, err := s.ReadFile(id, "entry/item")
		if err == nil && string(data) != "inside" {
			close(stop)
			<-done
			t.Fatalf("escaped root: %q, %v", data, err)
		}
	}
	close(stop)
	<-done
}
