# Now context

`internal/nowctx` builds the short note with the current date, time and place
that goes to the model with every request. A model has no clock, so without it
the model guesses the date.

- **Settings:** an optional IANA time zone (for example `Europe/London`; empty
  means UTC) and an optional location text.
- **Places:** a bundled, offline list of "City, Country" entries (`places.txt`)
  that the settings offer as suggestions for the location. It is only a
  convenience: any text passing `CleanLocation` is still accepted, because the
  location is stored as free text.
- **ValidTimezone:** accepts empty or a zone Go can load, up to 64 bytes.
- **CleanLocation:** trims the text and rejects control characters (so it cannot
  add lines to the prompt), invalid UTF-8 and more than 200 bytes.
- **Render:** gives one sentence with the local date, zone and UTC offset. The
  location is labelled as data, not an instruction. An unknown zone falls back
  to UTC.
