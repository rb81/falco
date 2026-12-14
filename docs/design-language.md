# Design language

The rules every page of the web interface follows. They live in
`internal/web/static/app.css` (tokens and components) and `ui.js` (helpers).
New screens reuse these parts; they do not add one-off styling.

## Principles

1. **One record, one row or card.** Never run facts together in a single line
   of text. Name first, then separate facts (status, channel, time), then actions.
2. **Words carry meaning, colour only supports it.** A status is always a word
   (a *pill*), never just a coloured dot.
3. **The primary action is obvious.** One filled button per card or page header.
   Secondary actions are plain buttons, quiet ones are ghost buttons, and
   destructive ones are red and confirmed when they cannot be undone.
4. **Decide where you are.** An approval request appears where the user already
   is: a dialog over the chat that caused it, with the Review page and a sidebar
   count as the fallback. Both use the same card.
5. **Empty states explain.** They say what will appear and when.

## Spacing

One scale: 4, 8, 12, 16, 24, 32 px (`--s1` to `--s6`).

- Gap between cards or rows in a list: 16 (`.stack`).
- Gap between page sections: 24 (`.stack-lg`).
- Card padding: 16. Header, body and footer are separate bands (`.card-top`,
  `.card-body`, `.card-foot`).
- Cards have no outer margin; the container's gap sets the space, so it is
  always equal.

## Components

| Part | Use |
| --- | --- |
| `.page-head` | Page title, one-line intro, page-level action (right). |
| `.section-head` | Section title with an action on the right and a hint below. |
| `.subtabs` + `.count` | Switching between peers on one page (Review). Counts show what needs attention. |
| `.rows` > `li` | Lists of people or items: `.row-main` (title, sub, facts) and `.row-actions`. |
| `.card.flush` | A message or account: `.card-top`, `.card-body`, `.card-foot`. |
| `pill(text, kind)` | Status word: `ok`, `warn`, `bad`, `info` or neutral. |
| `metaLine(...)` | Quiet line of small facts (who, when). |
| `emptyState(icon, title, text)` | Empty list. |
| `icon(name)` | One shape per meaning. No two navigation entries share an icon. |

## Accessibility

- Text contrast 4.5:1, controls 3:1; both colour sets (light and dark) use the same roles.
- Everything works with the keyboard. Tabs use arrow keys; focus is always visible.
- Targets are at least 32 px high (small buttons) or 40 px (default).
- Layout reflows at 320 px: rows and card footers wrap, nothing scrolls sideways.
- Animation stops when the system asks for less motion.

## Responsive behaviour

Below 860 px the sidebar becomes a drawer. Below 680 px a row's actions move
under its text. The page column is at most 1080 px wide.
