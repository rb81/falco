<!-- Describes the encrypted backup archives: what they contain, the format, and the packages and page that create, schedule, verify and restore them. -->
# Backup and restore

Backups protect a Falco data directory: one encrypted archive holds a
consistent snapshot of the database together with the secrets master key, so a
restore recovers chats, Library files, settings and every stored credential.
The core package is `internal/backup`; the settings page, scheduled backups and
the restore flow build on it.

## What a backup contains

| Entry | Source | Why |
| --- | --- | --- |
| `falco.db` | `VACUUM INTO` snapshot of the live database | consistent copy while the app keeps running; holds chats, content, Library originals, attachments, artifacts, plugin records and the encrypted secrets |
| `keys/master.key` | read through `secrets.ReadKeyFile` | without it a restored database cannot decrypt any credential; the strict key checks apply, so a bad key file fails the backup |

Downloaded models, voice data and the embedding engine (`models/`, `voice/`,
`runtime/`) are not included: they are re-downloadable. A backup never contains
other backups.

## Archive format (version 1)

- **Header (plaintext, 67 bytes):** magic `FALCO-BACKUP`, format version,
  Argon2id parameters (iterations, memory, threads), a random 16-byte salt, a
  random 12-byte base nonce, and a 16-byte key check (the first 16 bytes of an
  HMAC-SHA256 of a fixed message under the derived key). A wrong passphrase fails at open against the
  key check, with a clear error, instead of surfacing later as a decryption
  failure. The header is the associated data of every record, so altering it
  breaks authentication.
- **Records:** the payload (a tar stream of the two entries) is encrypted in
  chunks of at most 1 MiB of plaintext. Each record is a big-endian length
  followed by AES-256-GCM ciphertext; the per-record nonce is the base nonce
  with its last four bytes XORed with the record counter. Chunking keeps large
  databases out of memory.
- **Terminator:** a zero-length record whose tag authenticates the empty
  plaintext under the next counter. A stream cut short, extended with trailing
  bytes, or missing its terminator always fails verification.

Key derivation is Argon2id (default 3 iterations, 64 MiB, 4 threads) from
`golang.org/x/crypto`, already a dependency; encryption is AES-256-GCM from the
standard library. Readers take the parameters from the header and refuse
out-of-range values, so a crafted header cannot force unbounded memory or
iterations. Archives larger than 8 GiB of plaintext are refused.

## Core operations (`internal/backup`)

- `Create` snapshots the database, reads the master key and writes the archive
  atomically into the backups directory (temp file, sync, rename, owner-only
  0600). Names carry the kind and UTC time — `falco-backup-scheduled-<ts>` or
  `falco-backup-once-<ts>` plus `.falco-backup`, with a numeric suffix on a
  same-second collision — so listing and retention need no side data.
- `Open` + `Extract` materialize an archive into a directory, refusing any
  entry other than the two known ones, duplicates, non-regular files and
  existing destination files; extracted files are 0600 and the keys directory
  0700.
- `Verify` decrypts the whole archive into a temporary directory, checks the
  master key's size and runs SQLite's `integrity_check` on the snapshot,
  without applying migrations.
- `List` returns the archives newest first; a missing directory is an empty
  list.
- `Purge` removes the oldest *scheduled* archives beyond a keep count (refusing
  keep < 1 and never removing the newest). The caller must verify a newer
  archive first, so a bad new backup never costs an older good one.
- `SweepOneTime` removes *one-time* archives older than a max age, measured
  from the time in their name; scheduled archives are never touched.
- `Snapshot` wraps `VACUUM INTO` and checks the destination does not exist
  first, because SQLite silently overwrites a near-empty file (it treats it as
  an empty database) even though it refuses an existing valid database.

Passphrases are at least 12 characters (`MinPassphraseLen`), enforced on every
write path. The passphrase is never stored by this package; how scheduled
backups keep theirs is described with the scheduling flow.

## HTTP API and the Settings page

`backup.Service` binds the operations to one data directory; the app wires it
into the web layer, which serves the Settings > Backup tab
(`settings-backup.js`). Every endpoint needs a session, and the state-changing
ones need the CSRF token like the rest of `/api`.

| Request | Result |
| --- | --- |
| `GET /api/backups` | the archives newest first: name, size, created (RFC3339), `one_time`, and for one-time archives `expires` and `expired` |
| `POST /api/backups` | body `{"passphrase": "…"}`; creates a one-time archive, 201 with its row. A passphrase under 12 characters is 400 |
| `GET /api/backups/{name}/download` | the archive bytes as an attachment; the name is validated, so the path cannot traverse; unknown names are 404 |
| `DELETE /api/backups/{name}` | removes the archive, 204; unknown names are 404 |
| `GET /api/backups/schedule` | the saved schedule: `enabled`, `interval`, `retention`, `passphrase_set`, and `last_run` once a scheduled backup has run |
| `PUT /api/backups/schedule` | body `{enabled, interval, retention, passphrase?}`; saves the schedule. An empty passphrase keeps the one on file; enabling without any is 400 |
| `GET /api/backups/restore` | whether a restore is staged and waiting (`staged`, `name`) |
| `POST /api/backups/{name}/restore` | body `{"passphrase": "…"}`; verifies and stages the stored archive. Wrong passphrase or an unverifiable archive is 400, an unknown name 404 |
| `POST /api/backups/restore` | multipart upload (`file` + `passphrase` parts only) of an archive to recover onto a fresh installation; same staging and error mapping. The body limit matches the format's own bound |

Without the dependency wired, every endpoint answers 501.

### The Settings page

The page follows the design language:

- Two tabs above the archives table: **Back up now** (the default; passphrase,
  repeated, one primary action, inline errors, and an inline success notice
  that points at the list) and **Schedule a backup** (switch, interval,
  retention, a passphrase asked only when switching on, one save, and a status
  line naming the last run).
- The table sits directly under the tabs, with kind pills, size and an honest
  expiry label ('in 6 d', or an Expired pill once a one-time archive has
  lapsed but not yet been swept).
- Each row downloads through a plain link — allowlisted in the same-origin
  gate like attachments, so it works without JavaScript routing — and its row
  menu offers Restore (a dialog that asks only for that archive's passphrase,
  explains the rollback copy and stays open on a wrong passphrase) and Delete,
  last and confirmed.
- A Restore from a file… button in the list head stages an uploaded archive
  for fresh installations, and a staged restore shows a notice above the tabs.

## Scheduled backups

The schedule lives in one `backup_schedule` row (schema v81): enabled,
interval (`daily` or `weekly`), retention (1–100, default 7) and the last run
time. `Service.Run` is the housekeeping loop the app starts with its other
background loops; it checks once a minute:

- **Due run:** when enabled and the interval has passed since the last run
  (enabling resets the last run, so the first backup is due within a minute),
  the loop reads the passphrase file, creates a scheduled archive, **verifies
  it**, purges older scheduled archives beyond the retention count and only
  then marks the run. A failed pass changes nothing and is retried in full on
  the next tick, so a bad new backup never costs an older good one.
- **Expiry sweep:** one-time archives older than `OneTimeMaxAge` (7 days,
  measured from the time in their name) are removed on every pass, scheduled
  or not.

**The passphrase file.** Scheduled backups need their passphrase without
anyone typing it, but it must not sit in the database: an archive contains
`falco.db` and `keys/master.key`, so a database-stored passphrase could be
recovered from the archive itself and would protect nothing. It therefore
lives in `keys/backup.passphrase`, an owner-only 0600 file beside the master
key, written and read with the same strictness (owner-only directory, no
symlinks, no hard links, sane size; refused off-Linux like the secrets keys).
The file is excluded from archives. Disabling the schedule removes it;
changing the passphrase leaves older archives on the old one, and the UI says
so. `SaveSchedule` refuses to enable without a passphrase.

## Restore

Restore never overwrites a running installation. `Service.Stage` opens the
archive (a wrong passphrase fails at the key check), extracts it into a temp
directory under `restore-staging/` in the data directory, runs the same
integrity check as `Verify`, and only then replaces any previous staged
restore — so a bad archive never destroys a good staged one. The web endpoints
above stage a stored archive or an uploaded one; the Backup page shows a
notice while a restore waits.

`ApplyStaged` runs in `cmd/falco` before the data directory is opened. It
re-checks the staged copy, moves the current data into a rollback copy at
`<data>/restore-rollback/<time>`, and moves the staged content into the data
directory. The swap moves the data directory's *contents*, never the directory
itself, and never writes outside the data directory: the rollback copy lives
inside it, so a mount-point data directory works even when its parent is not
writable. All moves stay on the data directory's filesystem (renames; the
copy-then-delete fallback only covers a nested mount inside it). A marker file
in the staging area names the rollback copy and the swap phase while the swap
runs, so an interrupted swap is undone deterministically at the next start and
the staged restore is put back whole; a swap that fails is undone immediately
and reported, and startup continues on the previous data with the staged
restore still waiting. Earlier rollback copies are preserved untouched and
skipped by later swaps — delete them by hand when you no longer need them. A
staged copy that fails verification is refused and left for the owner.
Restoring an older archive into a newer binary is safe — migrations run
forward; the existing schema check refuses the reverse. The staged notice on
the Backup page offers a **Restart now** button that restarts the process
from the UI (see [web](web.md)), so applying a restore needs no terminal.
