# Design language

The rules every page of the web interface follows. They live in
`internal/web/static/app.css` (tokens and components) and `ui.js` (helpers).
New screens reuse these parts; they do not add one-off styling.

## Identity: "Stoop"

Cool slate neutrals, one signal amber, tight radii, quiet hairline borders and
no decoration that carries no meaning. It should look precise and calm, like
an instrument, not like a toy or a desktop-toolkit default. Dark mode follows
the system setting and uses the same roles.

## Tokens

All tokens are at the top of `app.css`. Rules below them use tokens only; a
test (`internal/web/design_test.go`) fails on raw colours, font sizes or radii.

| Group | Tokens |
| --- | --- |
| Surfaces | `--bg`, `--side`, `--surface`, `--raised`, `--hover` |
| Text and lines | `--text`, `--muted`, `--line` (decorative hairlines), `--control` (borders of inputs and buttons, 3:1) |
| Amber | `--accent` (fills primary actions, always with `--accent-text`), `--accent-ink` (amber as text, links, tab lines, indicators), `--accent-soft` |
| Status | `--ok`, `--warn`, `--bad`, `--info`, each with `-soft`; `--ok-solid` and `--warn-solid` for dots and bars |
| Type | `--t-xs` .75, `--t-sm` .875, `--t-base` 1, `--t-md` 1.125, `--t-lg` 1.375, `--t-xl` 1.75 rem; system font stack (the content security policy allows no external fonts) |
| Shape | `--r-1` 4, `--r-2` 8 (controls), `--r-3` 12 (cards and dialogs), `--r-pill` |
| Spacing | `--s1`..`--s6` |
| Other | `--focus`, `--scrim`, `--shadow-2` (menus, dialogs and toasts only) |

Amber and the warning colour are close in hue, so a warning always carries an
icon and a word; amber is for things you can act on.

## Feedback: which one to use

| Situation | Use |
| --- | --- |
| Something you just did worked ("Saved.") | `toast(text)` |
| Something you just did failed | An inline `.notice.bad` next to the control, and `toast(text, "bad")` if the control is out of view |
| A problem that stays until fixed | Inline `.notice` (`bad`, `warn`, `info`) |
| An ongoing state (checking, connected, last checked) | `statusLight` or `pill` |
| Something that happened while you were away | The notification bell |

Errors never rely on a toast alone. Toasts have four kinds: `ok` (default),
`info`, `warn`, `bad`. Each shows an icon and words and has a dismiss button.
`ok` and `info` are announced politely and fade after 5 seconds (hover or focus
keeps them); `warn` and `bad` are announced at once and stay until dismissed.
Notices, toasts and the notification pop-up share one look: soft status
background, a 3px status edge, icon plus words.

## Principles

1. **One record, one row or card.** Never run facts together in a single line
   of text. Name first, then separate facts (status, channel, time), then actions.
2. **Words carry meaning, colour only supports it.** A status is always a word
   (a *pill*), never just a coloured dot.
3. **The primary action is obvious.** One filled button per card or page header.
   Secondary actions are plain buttons, quiet ones are ghost buttons, and
   destructive ones are red and confirmed when they cannot be undone.
4. **Decide where you are.** An approval request appears where the user already
   is: a dialog over the current page, with the Review page and a sidebar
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

- Text contrast 4.5:1, controls, focus rings and status graphics 3:1, in both colour sets. `internal/web/design_test.go` checks the token pairs.
- Everything works with the keyboard. Tabs use arrow keys; focus is always visible.
- Targets are at least 24 px (WCAG 2.2 minimum); in practice 26 px for dismiss icons, 32 px for small buttons and 40 px by default.
- Layout reflows at 320 px: rows and card footers wrap, nothing scrolls sideways.
- Animation stops when the system asks for less motion.
- Status icons and dots have a text alternative; colour is never the only cue.
- Not yet verified by people or tools: screen readers, browser rendering, 200% zoom and text-spacing overrides. Contrast and token rules are checked by tests only.

## Responsive behaviour

Below 860 px the sidebar becomes a drawer. Below 680 px a row's actions move
under its text. The page column is at most 1080 px wide.
