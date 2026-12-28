# Design language

The rules every screen of the web interface follows. Tokens and components live
in `internal/web/static/app.css`; shared building blocks live in `ui.js` and the `ui-*.js` files. A new
screen uses these parts and the placement rules below. It does not add
one-off styling, margins or sizes. `internal/web/design_test.go` enforces the
token rules and the palette contrast.

## Quick rules

Read these first; the sections below give the detail.

1. **Tokens only.** No raw colours, sizes or radii. Colours by role (`--ink`, `--accent`, status), six type sizes (`--t-xs`..`--t-xl`), radii `--r-1`..`--r-3`, spacing `--s1`..`--s6`.
2. **Space comes from the container's `gap`**, never from margins on children.
3. **Reuse the shared parts** in `ui.js` and the `ui-*.js` files (`pageHead`, `card`, `dataTable`, `settingRow`, `helpTip`, `toast`, `menuButton`, `select`) before writing new markup.
4. **A page** is a page head (title, one main action, one-line lede) and a column of at most 960 px with sections 24 apart.
5. **A card** has head, body, foot in that order. Foot buttons are right-aligned with the primary last; one primary per card; a destructive action sits alone at the far left as a ghost danger button and is confirmed.
6. **A table** (`dataTable`) comes in two variants: **simple** for read-only metrics, facts or permissions (always `flush: true` inside a card), and **collection** for manageable lists directly under a section head or toolbar. Use a card per record only when facts cannot fit in one short cell.
7. **Feedback:** `toast` for a success, an inline `.notice` for a failure or a problem that stays; errors never rely on a toast alone. Every failed load uses the one standard notice (see Feedback below). Status uses a pill or `statusLight` with a word or icon, never colour alone.
8. **Empty state:** icon, one-line title, one muted sentence, the main action if the user can create something.
9. **Popups** (`select`, `combo`, `menuButton`, `helpTip`) use the shared popover, never an inline layout. Dialogs scroll their content; a form that needs most of a screen is a page.
10. **Accessibility (WCAG 2.2 AA):** text 4.5:1, controls and focus 3:1, full keyboard use with a visible focus ring, targets at least 24 px, reflow at 320 px.
11. **Navigation icons are never repeated** across main navigation, core settings tabs and adapter settings tabs; a new tab needs a new icon in `ICONS` (`ui.js`).
12. **Human words, not machine values:** enums, IDs, raw timestamps and hashes stay out of user-facing copy; labelled facts go in `settingsFacts` (a quiet `metaLine` is only for transient who/when/where, never labelled facts).
13. **Refreshing pages update in place** — open tabs, focus and scroll survive; a failed poll shows a notice with Retry.
14. **Create and edit forms and multi-table reviews are pages, not modals.** A collection is one neat table under a section head or encapsulated toolbar; creating opens `#/path/new`, clicking a row opens `#/path/<id>` with inline editing, and multi-table reviews are pages too. Modals are only for confirmations, tiny one-field prompts and small choices.
15. **One search per page.** Scope is chosen with checkboxes or filters inside the toolbar, never with a second search box.
16. **Row actions follow one order:** the one or two most common safe actions sit in the row as icon buttons; everything else lives in the row's `...` menu, safest first, destructive last; Delete is always the last menu item and is always confirmed.
17. **Help tooltips:** keep page ledes to one short sentence and put field or setting explanations and examples in `helpTip` beside the label instead of inline prose paragraphs.
18. **Change the language, change this document.**

## Identity

Calm, precise and light: neutral greys, near-black ink for the main action,
one blue for "selected, on or a link", hairline borders, tight radii and no
shadows except on things that float. Dark mode follows the system setting and
uses the same roles. No decorative colour, gradients or glow.

| Role | Token | Used for |
| --- | --- | --- |
| Ink | `--ink` / `--on-ink` | The primary button. Nothing else is filled dark. |
| Accent (blue) | `--accent`, `--accent-soft`, `--on-accent` | Links, the selected nav item and tab, switches that are on, the focus ring, progress. |
| Status | `--ok`, `--warn`, `--bad`, `--info` (+ `-soft`) | Pills, notices, toasts. Always with a word or icon. |
| Surfaces | `--bg` page, `--side` sidebar, `--surface` cards, `--raised` wells and table heads, `--hover` | |
| Lines | `--line` decorative hairlines, `--control` borders of inputs and buttons (3:1) | |

## Type

Font stack: Inter when installed locally, then the system UI fonts (the
content security policy allows no external fonts).
Six sizes, one job each. Nothing else.

| Token | Size | Job |
| --- | --- | --- |
| `--t-xs` | 12 | Meta lines, table heads, counts, pills |
| `--t-sm` | 13 | Hints, secondary text, small buttons |
| `--t-base` | 14 | Everything else: body, labels, controls, table cells, names |
| `--t-md` | 16 | Card and section titles; chat messages |
| `--t-lg` | 20 | Page title (one per screen) |
| `--t-xl` | 24 | Sign-in and empty chat only |

Weights: 400 text, 500 buttons and nav, 600 names, titles and table heads.
A name inside a card (a provider, a calendar) is `--t-base` 600, so it is
never visually louder than the card title above it.

## Shape and spacing

Radii: `--r-1` 4 (tiny chips), `--r-2` 6 (buttons, inputs, menus), `--r-3` 10
(cards, dialogs, tables), `--r-pill`. Spacing: `--s1`..`--s6` = 4, 8, 12, 16,
24, 32. Controls are 36 px high (small 28, icon 32); never below 24.

**Space is set by the container with `gap`, never by margins on children.**

| Where | Rule |
| --- | --- |
| Between sections on a page | 24 (`.stack-lg`) |
| Between cards in a list | 16 (`.stack`) |
| Inside a card: header, body items | 16 between every direct child (`.card-body` gap) |
| Card padding | 24 horizontal on head, body and foot; vertical: head 24 top, body 16 top / 24 bottom, foot 12 |
| Label, control, hint in a field | 8 |
| Buttons side by side | 8 |
| Table cell | 12 vertical, 16 horizontal |

## Screen anatomy

1. **Page head** (`pageHead(title, lede, action)`): title (`--t-lg`) left,
   the page's one main action right, a one-line lede below. Nothing else sits
   above the content. The lede wraps at 64ch on purpose — a comfortable
   measure for reading — so keep lede copy to one sentence that usually fits
   one line; this wrap is deliberate and documented, not a bug. The action
   stays on the same line, pinned right: a long title or lede wraps inside its
   own block and never pushes the action below it (the same rule holds for
   section heads and card heads).
2. **Content**: a column at most 960 px wide, sections 24 apart.
3. **Section**: an optional section head (`--t-md` title, hint, action right)
   followed by a card or table. A count of items belongs in the section head
   as a neutral `.count` badge, never as floating text.
4. **Settings workspace**: opens full-screen as two panes — a navigation rail on
   the left and a content column up to 920 px wide on the right (see Settings
   navigation).
5. **Sidebar rail**: the app's destinations sit at the bottom of the sidebar in
   collapsible groups — Work (Tasks, Review, Mailbox, Timers, To-dos), Knowledge
   (Library, Files, Memory, Contacts), System (Settings, Log out). Each group
   header is a button with `aria-expanded` and a chevron that turns when
   collapsed; the choice is remembered in localStorage, and routing into a
   collapsed group opens it so the current destination is never hidden. Groups
   keep the list from growing endlessly without hiding destinations behind
   menus; if the rail ever outgrows the window, whole rarely-used groups move
   into a single "More" popover, not per-item menus.

## Toolbars and encapsulation

Every search, filter and navigation aid sits in an **encapsulated toolbar**:
one bordered, raised well (`.toolbar` carries the border, `--raised`
background, `--r-3` radius and padding) directly under the page head and above
the list it controls. The same component is used on every page — Tasks,
Library, Files, Memory, To-dos, Review, Settings lists — so a search box never
floats as bare text on one page and sits in a well on another. A toolbar with
more controls than fit one neat row stacks two rows (`.toolbar.cols` with a
`.toolbar-row` per row): the search and its main choice on the first row, the
remaining filters under it, so include choices and filters never squeeze the
search box or wrap in the middle of a control. Breadcrumbs
(the Files page folder path) get their own encapsulated bar in the same style,
with quiet link steps and a chevron spacer between them; the current location
is plain text marked `aria-current`, never a hover-effect button.
A page has exactly one toolbar and one search box; what the search covers is
chosen with checkboxes or selects inside that toolbar ("include…"), never with
a second search box elsewhere on the page.

## Popups and menus

Drop-downs (`select`, `combo`), action menus (`menuButton`) and help tooltips
(`helpTip`) never sit inside their parent's layout. The popup is a manual
popover in the top layer, so no dialog, card or scroll area can clip it. It is
placed with fixed coordinates taken from its trigger (`placePopup` in
`ui-listbox.js`): below when it fits, above when there is more room there,
never wider than the screen. It follows the trigger on scroll and resize and
closes if the trigger leaves the screen. Keyboard: arrows move, Enter chooses,
Escape and Tab close, and focus returns to the trigger. A click elsewhere closes
it. Use `menuButton` for secondary actions that do not fit at narrow widths. Any
floating panel (the notification panel included) uses this shared popover, never
a hand-placed absolute box.

## Help and tooltips

`helpTip(text, label)` is a subtle `?` icon button (`24 px` target) placed
beside a field label, setting row label, card title or section heading. It uses
the shared top-layer manual popover (`placePopup` in `ui-listbox.js`) so no card
or scroll container clips it.

- **Interaction (WCAG 2.2 AA 1.4.13):** opens on hover, keyboard focus or
  click/tap; stays open while the pointer hovers the tooltip itself; closes on
  Escape, blur, pointer leave or a click outside.
- **Inline text vs tooltips:**
  - **Inline:** one-sentence page lede (about 15 words or fewer), required input
    bounds or formats (`0.5 to 2.0`), live state (`Saved. Leave empty to keep.`,
    `Last checked 3 min ago`), and mandatory warnings, errors or consent
    disclosures.
  - **Tooltip (`helpTip`):** explanations of what a setting means, why to change
    it, and examples (`For example, Europe/London`).

## Dialogs

A dialog (`openDialog`) keeps its head fixed and scrolls its content: the body
never pushes the foot buttons out of reach, however long the form. A long
option list inside a dialog (prerequisites, destinations) caps its own height
and scrolls (`.dest-list` pattern), instead of stretching the dialog. A form
that needs most of a screen is a page with a back link, not a modal. Destructive
dialog actions focus Cancel, never the destructive button (`confirmDialog` with
`danger` set does this).

**Approval carousel.** When several approval requests arrive back to back, they
show one at a time in a single dialog: Previous and Next buttons with a
"Request N of M" counter sit above the card, and "Dismiss all" closes the
dialog. Each card carries its own decision buttons and a "Decide later" that
skips just that request. A single request shows no carousel controls — the
card's own "Decide later" covers dismissal.

## Top bar

The top bar puts the title first (up to two lines), then the workspace tag,
run status, usage meter and actions. Working is shown by three animated dots;
review uses a warning icon. Both have accessible labels, and reduced motion
keeps the dots still. The Tasks shortcut shows a pulsing icon and a count
instead of a sentence. When the bar itself is 680 px wide or less, actions
collapse into one "Chat options" menu and the workspace tag and meter text
are hidden when the meter has a bar. Below 480 px the usage button becomes
an icon, with a warning symbol when nearly full. Per-chat autopilot is an
icon button whose dot is hollow when off and green when on.

## Chat actions and select mode (sidebar)

The list has no "Chats" or "Select" row; it starts with the workspaces. Actions
on a chat are found by gesture, not by a permanent button:

- **Right-click** a chat (or the Menu key / Shift+F10 on a focused one) opens a
  context menu (`contextMenu` in `ui-components.js`): **Select chat**, **Move to
  workspace…**, **Delete chat**. It uses the same popup and keys as
  `menuButton`.
- **Long press** (touch or pen, 500 ms) on a chat starts select mode with that
  chat ticked; the lift does not open the chat.

In select mode checkboxes appear on the chats and, one per group, on each
workspace heading and the "No workspace" heading; a group checkbox picks that
group only and is half-ticked for a partial pick. A panel at the top of the list
has a header row with a short count ("Select chats" / "3 selected") and a
bordered **Done** button, a **Select all shown** / **Clear selection** toggle for the
chats on screen, and a full-width row with **Move** and **Delete n** (danger,
count included). Picked rows get the accent tint plus an accent edge. Move
opens a dialog with a radio list of places (`.dest` rows, never a dropdown).
Destructive actions confirm with the count in the dialog title and button.
Focus moves to the panel when the mode starts; **Done** or Escape ends it and
focus returns to the open chat.

While chats are deleted the panel shows "Deleting n of N…", a `<progress>`
(its native progressbar role) and **Cancel**. If the job ends with failures, an
inline `.notice.bad` lists the chats that failed and offers **Retry** (sends only
those ids again) and **Dismiss**.

## Pages that refresh themselves

A page that polls (task detail, search index, voice downloads, notification
counts) updates in place: it never rebuilds the whole page under the user. An
open tab stays open, scroll position and keyboard focus survive, and typed
input is not wiped. Redraw only what changed (compare a signature of the data,
as `settings-search.js` does for its cards). A failed poll is shown, not
swallowed: an inline `.notice.bad` with Retry, and the last good data stays
visible. Fetch only what the page needs — one section's failed request must not
blank unrelated sections, and every section shows a loading line while it
loads.

## Settings navigation

Settings opens as a full-screen two-pane workspace. Entering Settings hides the
main chat sidebar without changing the user's saved sidebar state; leaving
Settings restores it.

- **Left rail:** `240 px` wide on the `--side` surface with a hairline right
  border. It starts with a `← Back` link returning to the previous screen (or
  `#/chat`), followed by three labelled groups: **Agent**, **Connections** (one
  tab for each adapter with an installed plugin) and **System**. Group labels
  are `--t-sm`, muted, 600, and are hidden when the tabs become a row on narrow
  screens.
- **Right stage:** holds the page head and a content column up to `920 px` wide
  (all for content, not shared with the rail), with sections `24 px` apart.
- **Saving and raw JSON:** do not repeat a blanket `"Changes take effect
  straight away"` banner across tabs — auto-saving switches confirm with a
  toast, and forms use explicit save buttons. Pages with raw JSON offer a quiet
  **Technical** toggle button in the page head instead of repeating the page
  title in a horizontal `subTabs` bar.
- **Narrow viewports:** below `860 px`, the rail becomes a horizontal scrollable
  tab strip and the `← Back` link sits in the top bar.

Notices an adapter adds to its page use the standard `.notice` with a title, one
sentence and at most one link button.

## Cards

`card({ title, hint, help, status, actions, body, foot })` is the only card. Its
parts are always in this order:

1. **Head**: title (`--t-md` 600), optional `helpTip`, and hint (`--t-sm` muted)
   at the left; at the right, either a status pill or header actions.
   `.card-head:last-child` keeps full `24 px` bottom padding so a head-only card
   never collapses against its bottom border.
2. **Body**: fields, setting rows, notices, tables. 16 between children.
3. **Foot** (only if the card has a save or main action): a tinted band with a
   top hairline. Buttons are **right-aligned, primary last**. A destructive
   action sits alone at the far left as a ghost danger button.

When a single save transaction spans several subjects, they do **not** become
separate cards with a save bar floating under them:

- The form is **one card**: each subject is a bordered subgroup inside the card
  body — a `fieldset.group` with its `legend` naming the subject (the pattern
  the voice model page uses for its Sources) — and the shared `Save changes`
  sits in the card's own foot, so it is unmistakable which groups the button
  saves. Subgroups never become cards of their own.
- A read-only facts table inside a `fieldset.group` sits **flush** with it: the
  group is the box, so the table keeps no border of its own and its edge cells
  line up with the group's padding (the Search index page's Pieces by source
  subgroup is the example). The same subgroup pattern also holds read-only
  breakdowns that belong to a status, not only form subjects.
- A foot whose buttons change with state (a download's actions) is a
  `.foot-slot` inside the card foot (`display: contents`, so its buttons take
  part in the foot's layout); the whole foot hides while it has no buttons, so
  an empty foot never shows as a bare grey band.

A card holds one subject. Do not put a toggle, a result and a button in one
loose row; give each its own row in the body and put the buttons in the foot.
One control has one name: a switch inside a `settingRow` shows only its On/Off
state words beside the track (pass `texts` to `switchEl`), never a second copy
of the row's label, and the same setting is the same control on every tab (an
on/off setting is a `settingRow` switch everywhere, never a "Turn off" button on
one tab and a switch on another).

A list of on/off items whose state words change length (a tool server's tools)
does not use `settingRow`: each row (`.tool-row`) puts the switch in a **fixed
left column** (`.tool-toggle`) with its state word **underneath** in the smaller
size, and the item's name and description to the right (`.tool-text`). The
fixed column keeps every name aligned and the changing word never pushes the
row sideways.

## Chat widgets

A widget is a card an agent or plugin made, drawn inside the chat. The core
draws the container; the card only supplies the inside.

- **Container**: a sandboxed frame with a `--line` hairline and `--r-3` radius,
  sized to its content (narrow and tall is fine); it scrolls only when wider than the chat column or taller than its own width (1:1). Content that is
  longer scrolls inside the frame with a thin scrollbar.
- **Height**: as tall as the content (up to 1:1) unless the author sets one.
- **Caption**: under the frame, one discreet line with the label and the source
  ("Written by the assistant" or the plugin name), `--t-xs` muted, no band.
- **Inside the card**: no border, outline, shadow or background fill around the
  card itself; the container provides them. Use the design tokens
  (`var(--text)`, `var(--muted)`, `var(--line)`, `var(--s1)`..`var(--s5)`, `var(--r-2)`,
  `var(--t-sm)`), never raw colours or sizes. Links must be `https` and open in a new tab.

See `docs/cards.md`.

## Where things go

| Element | Placement |
| --- | --- |
| Save, Test and save, Apply | Card foot, right, primary last |
| Remove, Delete | Card foot, far left, ghost danger; or the last icon in a table row |
| Add something (provider, server, contact) | Right side of the section head or page head; repeated in an empty state |
| Row actions in a table | Last column, right-aligned, small ghost buttons or icon buttons |
| On/off settings | A **setting row** (`settingRow(label, hint, control)`): text left, switch right, in the body. Never in a foot. |
| Dialog buttons | Right-aligned in the dialog foot: Cancel (ghost) then the action |
| Status of an object | A pill in the card head or a table column. Ongoing state in text ("Last checked 3 min ago") sits in the body, left. |

Buttons: **primary** (ink) is the one main action per card or page;
**secondary** (outlined) is any other action; **ghost** is quiet or in-row;
**danger** is red text and is confirmed when it cannot be undone. One primary
per card. Keep button sizes consistent: page-head CTAs, section-head CTAs and
card-foot buttons use standard `.btn` (`36 px`); `.btn.small` (`28 px`) is only
for inline notice actions and pagers.

## Lists and details pages

The standard shape for every collection page (Tasks, Timers, Memory, To-dos,
Library, Files, Providers, Workers, Skills, Tools, Channels, Calendars, File
accounts, voice models, Plugins, card templates):

1. **Page head** — title, one-line lede, one main action (usually "Add…").
2. **One encapsulated toolbar** (when search or filters apply) — the page's
   single search box plus its filters (see Toolbars and encapsulation).
3. **One neat collection table** — sits directly under `sectionHead` or the
   toolbar, never wrapped in an extra outer card. Human-readable columns only,
   in one order: **Name** (600, optional one-line `.sub`), **1–2 key facts**,
   **Status** pill, then **Actions** (see Row actions). No raw IDs, no empty
   columns, no column whose header word is repeated in every cell.
4. **Create, edit and review pages** — creating opens `#/path/new`; clicking a
   row opens `#/path/<id>` with a back link, the record's name as the `h1`,
   inline editable fields and actions (destructive far left, ghost danger,
   confirmed). Multi-table reviews (such as plugin upload review) are pages too,
   never modals.

A modal is only for confirmations, tiny one-field prompts and small choices.
Create and edit forms, record views and multi-table reviews are always pages.
When a record's details are short enough to fit one card, a card per record
(`recordCard`) is also acceptable instead of table-plus-page — but never a wide
table inside a modal.

**Accepted exceptions** (owner decision, 25 Dec 2026): these stay modals because
they are quick, scoped inputs or looks rather than forms a person works through:
renames and one-field prompts (chat, workspace, key entry, test recipient),
move destinations, a contact's address or label, the chat-scoped Autopilot
popover and usage readout, the Files move/rename browser, and the quick viewers
(artifact image, Library media, reference card, task answer passage). The approval carousel
and its decision cards are modals by design (see Dialogs). Anything longer or
that asks for a considered decision is a page.

## Row actions: menus, icons and text

One consistent approach everywhere:

- **In the row (table column):** only the one or two most common, safe
  actions, as `iconButton`s with tooltips and accessible names (open, edit).
  Destructive actions never appear as bare row icons — they live in the menu
  or on the details page, so they cannot be clicked by accident.
- **The `...` menu (`menuButton`)** is the standard home for every other row
  action. Items are ordered safest and most common first, destructive last;
  **Delete is always the last item** and always confirmed. Move operations
  come before Delete.
- **Text buttons** are for page-level and card-foot actions, not for
  per-row repetition.
- The same action looks the same on every page: same icon, same menu position,
  same words.

## Lists and tables

**Tag chips** (`.tag-chips` with `.tag-chip`, and `.global` for the Global one) show which scopes an object belongs to, inside a table cell. They are static, use only tokens and never carry meaning by colour alone. Changing them opens a dialog with a labelled `fieldset` of checkboxes.

`dataTable(columns, items, opts)` is the single table component, used in two
clear variants:

- **Simple table:** read-only metrics, reference lists, permissions or built-in
  read-only items. No toolbar and no row `...` menu (optional row click when
  linking to a related item). Inside a card, always use `card({ flush: true })`
  so the table runs edge-to-edge under the card head — never place a bordered
  `.table-wrap` inside a padded `.card-body`.
- **Collection table:** manageable records (`Providers`, `Workers`, `Skills`,
  `Tools`, `Channels`, `Calendars`, `File accounts`, voice models, `Plugins`,
  card templates). Sits directly under `sectionHead` (or an encapsulated
  `.toolbar` when search/filters apply), never inside an extra outer card.
  Standard column order: **Name** (600, optional one-line `.sub`) → **1–2 key
  facts** → **Status** pill → **Actions** (`...` menu, safest first,
  destructive last and confirmed). Clicking a row opens `#/path/<id>`; creating
  opens `#/path/new`.

One record per row, one line per row, each fact in its own column. Long text is
cut with an ellipsis and shown in full on the detail page or fold. Do not stack
facts on two lines inside a cell. Below 680 px each row becomes a labelled
block. A row that opens its record (`onOpen`) is focusable and opens with Enter
or Space; links, buttons and fields inside the row keep their own activation.

One exception to the ellipsis: a read-only reference text that must stay
readable in full where it sits (a plugin's permission details) uses a wrapping
cell (`cls: "wrap"`, `.col-wrap`). It wraps instead of cutting and takes the
table's spare width, so the neighbouring columns keep their natural size
instead of squeezing it to one character per line. It is for read-only simple
tables only, never for collection rows.

When several short states share a column (for example Approved and Approver),
use `stateIcon(name, label, kind)` instead of pills, and `iconButton` for row
actions that repeat on every row. Both carry the label as tooltip and
accessible name; the tooltip is the native `title`, so it is not shown to
keyboard users, who get the label through the accessible name.

A table row may carry one small secondary line under its name (`.sub`), such as a type and version; it is a label, not a second fact column. Settings > Plugins is an example, with an Edit link to a page for the record.

A record that has its own controls, results or tabs (an account, a tool
server) is a **card** with the same anatomy as above, stacked 16 apart.

**Prefer cards when a table cannot show everything.** A table is only right
when every fact fits in one short cell. If a record needs a progress bar, a
reason, several facts or more than two actions, if a cell would wrap or be cut,
or if the user needs the hidden part to decide, use a card per record (a
status area, actions) — `recordCard`/`recordList` in `ui-records.js` build
exactly this. Labelled facts (size, version, licence) go in a two-column facts
table (`settingsFacts`); a short quiet `metaLine` is only for transient
who/when/where, not labelled facts.
Never squeeze data into a table and hide the rest behind a details button.
The table-to-blocks breakpoint is viewport-based, so a wide table inside a
dialog still overflows on a desktop screen: dialogs hold cards or stacked
records, not wide tables.

**Human words, not machine values.** Status enums, record IDs, ISO timestamps,
hashes and internal keys never render raw in user-facing copy: map them through
a label table (the `TASK_WORDS` pattern), format times with `relTime` or a
locale formatter, and keep raw values for the Technical view only. A
truncated text (an ellipsis) is only allowed when the full text is reachable —
a detail page, a fold or a link.

## Feedback

| Situation | Use |
| --- | --- |
| Something you just did worked | `toast(text)` |
| Something you just did failed | Inline notice next to the control, plus `toast(text, "bad")` if it is out of view |
| A problem that stays until fixed | Inline `.notice` (`bad`, `warn`, `info`) at the top of the card body |
| An ongoing state | `statusLight`, `pill` or text |
| A failed progress check | Inline `.notice.bad` with Retry to resume watching the job; never report success while work is unfinished |
| A failed load (page, section, list, card) | The one standard load-failure notice below, with Retry |
| Happened while you were away | The notification bell |

Toasts have four kinds (`ok`, `info`, `warn`, `bad`), an icon, words and a
dismiss button. `ok` and `info` fade after 5 s (hover or focus keeps them);
`warn` and `bad` are announced at once and stay until dismissed. Errors never
rely on a toast alone: `failIn(slot, msg)` in `settings-common.js` shows the
inline notice and the toast together — use it (or the equivalent inline notice)
for every failed action, and say what failed in words a person understands.

**Where notices sit, and how long they stay:**

- A notice that describes the **page** (why a feature is off, what a page is
  for) sits directly under the page head, above the toolbar.
- A notice that describes the **list** (items waiting, a filter's effect)
  sits directly above the list, below the toolbar — never floating between
  other elements.
- A notice about **one record or one action** sits inside that record's card
  or next to its control, and clears on the next successful action.
- State notices (`info`, `warn`) are persistent while the state lasts — they
  are not dismissible, because they describe reality, not a message. Only
  toasts are transient. Never render a bare `null` or empty notice: build
  child lists with `h()`/`fill()` (which skip nulls) or filter before
  calling native `replaceChildren`, which stringifies null into the text
  "null".

### Load failures: one standard notice

Every failed load — a page, a section, a list, a card — shows
the same notice, built by `loadErrorNotice(what, reason, onRetry)` in
`ui-components.js`. Settings tabs are the one exception: they report into
the shell's single error box instead (see "Settings pages: one error box per
page" below). The notice:

- A `.notice.bad` box with `role="alert"`, containing a bold subject line
  (**"Could not load \<what\>."**, `what` in human words: "tasks",
  "this section", "the schedule"), the reason on its own line (`errMsg`,
  which reads "Cannot reach the server." when the server is unreachable),
  and a small **Retry inside the box** in its own row. Spacing comes from the
  notice's own gap, never from sibling layout, so Retry never floats
  unspaced under the text.
- `onRetry` re-runs the load (the page's, section's or card's own reload
  function); the button disables while it runs. A page-specific extra action
  (for example Files' "Return to root") may be appended to the notice's row.
- Where the last good content is still on screen (a refresh that failed), the
  notice sits **above** the kept content instead of replacing it.
- A load failure is never a bare toast, never a silent empty state, and never
  a notice without a way to retry (when a reload is possible). Action
  failures (save, delete, move) keep their own inline notices and toasts —
  this rule is only for loads.

### Settings pages: one error box per page

A settings page shows **one** load-error box, owned by the settings shell
(`settings.js`) and sitting directly under the page head. Tabs never render
their own load-failure boxes; they report through `settingsLoadError(what,
reason)` in `settings-common.js`:

- The **first** failure renders the full standard notice (subject, reason,
  Retry) and **hides everything below the box** — the updates banner and the
  tab body. The box replaces the page: a half-rendered tab (a form with no
  data behind it, an empty section head) never shows under the error.
  **Retry reloads the whole page** (the tab or detail build runs again) and
  brings the content back, not just the failed fetch.
- A later failure with the **same reason** is ignored (a dead server fails
  every fetch alike, so one box says it all). A failure with a **different
  reason** is appended inside the same box as a compact "Also could not load
  \<what\>." line, without a button.
- The updates check runs after the tab build and reports into the same slot,
  so it can never stack a second box.
- When a refresh later succeeds, `settingsLoadClear(what)` removes the box if
  the recovered subject heads it and reveals the content again.
- Failures **after** the page has loaded keep their own single inline notice
  where they happen: a live status poll (Search indexing, Voice downloads), an
  as-you-type lookup (voice search, model facts), or a job in progress
  (clean-up progress). These are contextual feedback, not page loads, and
  whole-page Retry would be wrong for them.

## Copy

One line per job. A page lede is one short sentence (about 15 words or fewer);
explanatory field and card prose moves into `helpTip` beside the label (see
Help and tooltips). Inline `.hint` text is kept to required input bounds or
formats and live state; longer mandatory warnings or consent disclosures use a
`.notice` in the body. Directions name the real place a control lives ("Add a
provider under Providers", not "under Models"), and a hint never describes a
control that is not there. The same action uses the same words everywhere ("Save
changes", one archive message), and a button says what happens while it works
("Saving…", not "…").

## Empty states

Inside the place the content would be: icon, a one-line title (`--t-base`
600), one muted sentence saying what will appear, and the main action if the
user can create something.

## Accessibility (WCAG 2.2 AA)

- Text 4.5:1; control borders, focus rings and status graphics 3:1, in both
  colour schemes. `design_test.go` checks the token pairs.
- Everything works by keyboard; focus is always visible (2 px accent ring).
- Targets are at least 24 px.
- Status never relies on colour alone: pills and lights carry words, icons have
  text alternatives.
- Layout reflows at 320 px; tables become labelled blocks; long pills wrap
  below 480 px; nothing scrolls sideways except code and wide Markdown tables.
- A chart (the Usage tab's 30-day bars) carries a worded legend and an
  accessible name with the numbers for every point, so it never relies on
  colour or hover alone.
- Stacked dialogs get unique heading IDs, `field()` targets the focusable
  control inside `select()` and `combo()` wrappers, and the mobile sidebar
  drawer traps Tab focus until closed.
- Focus rings keep the control's own border radius. Text fields and custom
  selectors draw the ring inside the border so scroll containers cannot clip it.
- Motion stops when the system asks for less.
- Not yet verified by people or tools: screen readers, browser rendering, 200%
  zoom and text-spacing overrides.

## Responsive

The desktop sidebar is 272 px wide. Below 860 px it becomes a 248 px drawer,
and settings navigation becomes a row of tabs. The Back Office title can wrap
when its sidebar controls leave less room. Below 680 px tables become labelled
blocks and card feet stack their buttons full-width.

Navigation icons are never repeated: main navigation (`NAV_GROUPS` in `app.js`), core settings tabs
and adapter settings tabs all use distinct icons.
`TestSettingsTabIconsAreDistinct` checks this, so give a new tab a new shape in
`ICONS` (`ui.js`).

Long tables page themselves. Pass `pageSize` to `dataTable` and it adds a
footer with the range shown and Previous and Next buttons. Settings tables use
`SETTINGS_PAGE` (10 rows); a list that fits on one page shows no footer.
