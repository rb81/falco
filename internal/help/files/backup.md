# Backups guide

Falco backups are encrypted archives of the whole data directory, managed on
the Settings > Backup page. This file is reference for answering questions
about them; the owner decides anything that changes data.

## What a backup contains

One archive holds a consistent snapshot of `falco.db` (chats, Library files,
settings, plugin records, encrypted credentials) plus `keys/master.key`, the
key that decrypts those credentials. Without the master key a restored
database cannot read any saved account. Downloaded models, voice data and
runtimes are not included; they re-download on demand.

## Passphrases

- Every archive is encrypted with a passphrase of at least 12 characters.
  Without it the archive cannot be opened; there is no recovery.
- A one-time backup ("Back up now") never stores its passphrase. It stays
  downloadable for 7 days, then is removed.
- Scheduled backups keep their passphrase in an owner-only file
  (`keys/backup.passphrase`) so they can run unattended. It is deliberately
  not stored in the database, because an archive contains the database and
  could otherwise decrypt itself. Changing the passphrase leaves older
  archives on the old one.

## Schedule and retention

Scheduled backups run daily or weekly (the owner's choice). The newest
`retention` archives are kept (default 7); older ones are purged only after a
new archive has been created and verified, so a failed backup never costs an
older good one.

## Restore

Restore is staged, never applied while Falco runs: the archive is verified
and materialized, then swapped in at the next start. The current data
directory is kept as a `<data>.pre-restore-<time>` rollback copy next to it,
so a restore can be undone by hand. Restoring happens from a stored archive
or an uploaded file (for a fresh installation). An archive made by a newer
Falco than the running one is refused; an older archive is migrated forward
on open.

## Talking to the owner about backups

- Never ask for, repeat or log a backup passphrase.
- If the owner asks to restore, point them at Settings > Backup; the agent
  has no restore tool.
- If asked where backups are stored: in the `backups/` folder inside the
  data directory, as `.falco-backup` files.
