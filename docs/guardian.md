# Guardian

The guardian is a core service that checks material against a policy using a
model the user chooses in Settings → Models (role `guardian`). It only reads and
answers, so it needs no tools. Any model that replies with text works.

## Use

`Judge(ctx, material, policy)` returns a verdict and never an error: any
failure becomes a quarantined `unchecked` verdict. A policy has:

- `scale`: verdicts, most severe first, for example `malicious`, `undetermined`,
  `benign`.
- `checks`: a list of things to look for.
- `threshold`: the verdict at which to quarantine, or `all`.

The verdict has a `level`, up to five short `reasons` and `quarantine`
(true when the level is at or more severe than the threshold). Only the core applies the
threshold; a plugin cannot override it.

## Who decides the threshold

The plugin's `inbound` metadata sets a default `quarantine_at`. If it also names
a `threshold_setting`, the user picks the level in the account's settings; an
invalid value falls back to the plugin's default. A plugin with no such setting
has a fixed threshold. See [plugin metadata](plugin-metadata.md).

## Safety

- The material is placed between random markers and the model is told it is
  data, not instructions.
- It fails closed: no model, a model error, an answer that is not understood or
  not on the scale, material over 120 KiB or an invalid policy all give the level
  `unchecked` and quarantine.
- This lowers the risk but does not remove it: a model can be wrong or fooled.
  That is why quarantined mail is hidden from the agent and accepted mail is still
  treated as untrusted.

Used for incoming mail; see [channels](channels.md#receiving).
