# Managed local files

> The managed-local plugin is no longer offered in the plugin catalog: the Library covers local storage. The backend below remains for existing installs.

`internal/managedfiles` provides bounded managed roots and is used by the
host-side `files.ManagedLocalBackend`, which is registered by `internal/app`.
The confinement implementation is Linux-only; other platforms return
`ErrUnsupported`, and the backend fails closed there.

A trusted caller opens a store under its application data directory with
`Open(dataDir, Limits)`. The store creates `managed-files` with private
permissions. `CreateRoot` creates a private directory with a random opaque ID;
the caller must persist that ID to reopen it. Closing a store retains all data.
There is no automatic deletion of stored files or roots.

`Mkdir`, `CreateFile`, `ReplaceFile`, `ReadFile`, `FileVersion`, `ReadPage`, `MoveFile`,
`DeleteFile`, `RemoveDir`, `List` and `ListPage` operate on a root ID and
root-relative names. `CreateFile` never overwrites; `ReplaceFile` requires a
matching content version. Both publish complete files atomically. `MoveFile`
moves a regular file within its root without overwriting; `DeleteFile` removes
a regular file. Both require the current version. `RemoveDir` only removes an
empty directory. There is no directory move.

The trusted caller may explicitly clean a previously authorized detached root
with `CleanupRoot(id, limit) (removed, done, err)`, where `limit` is 1 through
`MaxCleanupEntries` (100). Each call removes at most that many files and empty
directories, working from leaves upward. It does not remove the root itself.
`removed` counts successful removals even when an error follows. `done` means
the root was observed empty; when the limit is reached, call again to confirm.
The order is unspecified and a call is not atomic. No cursor is required, so
calls can resume after interruption. Symlinks,
hard-linked files, special files, invalid names and mount crossings fail closed.
`RemoveRoot(id)` separately removes only an empty root; a nonempty root returns
`ErrConflict` and a missing root returns `ErrNotFound`.

These are destructive low-level primitives, not an authorization or job system.
The caller must coordinate account bindings, recovery, active users and cleanup,
persist job state, and retry after interruption. It must prevent untrusted or
non-cooperating processes from modifying or moving the managed directory while
these calls run. The store serializes its own operations, but cannot atomically
check a name and unlink it against an external writer. Successful removal is
not a power-loss durability guarantee. No cleanup or root removal is automatic.

`ReadFile` returns the complete bounded file. `ReadPage` returns at most 16 KiB
plus four boundary bytes, a SHA-256 content version, the next offset and an
exact EOF flag. A nonzero offset requires the version from a previous read; a
mismatch returns `ErrConflict`. The entire bounded file is hashed before and
after the range read. Pages are bytes, not necessarily UTF-8, and callers must
maintain their own continuation sequence.
`FileVersion` returns a SHA-256 version and byte count with one bounded scan,
without allocating a whole-file byte slice. It retains the regular-file,
hard-link and size checks. A caller issuing references from a listing must
exclude other writers across listing, hashing and reference issuance; the
method itself is not an atomic snapshot against an external writer.

`List` returns at most 100 immediate entries in filesystem order and a `more`
flag. `ListPage` returns at most 100 immediate entries sorted by name and
strictly after its supplied name cursor. The cursor is an internal entry name,
not an agent or plugin interface. Directories with more than 10,000 entries
fail with `ErrLimit`. The files adapter wraps these locators in opaque,
instance-bound IDs and binds its continuation cursor to the operation, folder
and search query.

File, per-root and global byte limits are mandatory. Files are limited to at
most 50 MiB, relative names to 4 KiB, components to 255 bytes and depth to 32.
A complete scan of all roots is required before each creation; the scan fails
closed at 10,000 entries or on unsafe entries and I/O errors. Operations on one
store are serialized, including quota checks and writes. An advisory directory
lock prevents another cooperating store or process from opening the same store.
Replacement reserves enough quota for both old and new bytes at once, so it can
fail even when the final file would fit. This also accounts for a staged file if
the process stops before publication. These limits are not a filesystem
reservation: non-cooperating external writers can invalidate quota accounting.
The trusted caller must protect the data directory from untrusted local
modification.

The store uses a Go filesystem root and Linux `openat2` resolution beneath
directory handles. It rejects absolute and traversal paths, ambiguous
separators, symlinks, mount crossings, hard-linked files and special files.
Reading opens a verified regular inode through `/proc/self/fd`, so both
`openat2` and a usable proc filesystem are required. Atomic writes also require
`O_TMPFILE`, `linkat` and `renameat2` support on the target filesystem;
unsupported operations fail closed. Each write prepares and syncs an unnamed
inode before linking and renaming it. If publication fails, the operation
attempts to remove only its own staging entry. A crash or failed cleanup can
leave a complete staging entry; it remains visible and counted, never
automatically removed. Directory metadata is not synced, so success does not
promise survival of a power failure.

The application data directory itself is a trusted configuration input, not a
user-selected file location. Existing directories and files are not
permission-repaired. Errors are sanitized sentinels (`ErrInvalid`, `ErrNotFound`,
`ErrExists`, `ErrLimit`, `ErrUnsafe`, `ErrInUse`, `ErrConflict`, `ErrIO`,
`ErrUnsupported`); they do not contain host paths. Unsupported kernels or
unavailable proc access fail rather than falling back to unsafe resolution.

Schema v63 stores root IDs separately from instance bindings. Deleting an
account or uninstalling its plugin removes the binding but leaves the root
record and bytes detached. Recreating the same instance ID gets a new root;
it cannot recover the former binding. The app owner service can list detached
roots, recover a root to an enabled and approved managed-local account without an existing
binding, or queue bounded deletion. It serializes recovery and cleanup against
active owner operations and records cleanup progress in schema v65. If initial
root binding fails, the app removes the new empty directory; if removal fails
while the database is writable, it records the detached root for owner
recovery. If both cleanup and recording fail, the operation returns an error
instead of reporting success. Non-cooperating-writer coordination and
non-Linux implementation remain out of scope.
Recovery is an explicit administrator action, not an account-scoped worker
capability. Detached data may be recovered to a different managed-local account;
binding it to a remote backend is refused.
