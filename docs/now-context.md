# Now context

`internal/nowctx` builds the short note with the current date, time and place
that goes to the model with every request. A model has no clock, so without it
the model guesses the date.

- **Settings:** an optional IANA time zone (for example `Europe/London`; empty
  means UTC) and an optional location text. The settings are edited on the
  Agent settings tab and stored by `internal/instructions`; see
  [Agent instructions](instructions.md).
- **Places:** a bundled, offline list of "City, Country" entries (`places.txt`)
  that the settings offer as suggestions for the location. It is only a
  convenience: any text passing `CleanLocation` is still accepted, because the
  location is stored as free text.
- **ValidTimezone:** accepts empty or a zone Go can load, up to 64 bytes;
  rejects invalid UTF-8.
- **CleanLocation:** trims the text and rejects control characters (so it cannot
  add lines to the prompt), invalid UTF-8 and more than 200 bytes.
- **Render:** gives the local date and time, the zone name and the UTC offset,
  then tells the model to use them to resolve words such as today, tomorrow and
  this week instead of guessing the date. If a location is set, a further
  sentence adds it, labelled as data, not an instruction. An unknown zone falls
  back to UTC.
