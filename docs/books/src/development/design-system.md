# Design system (web console)

The console inherits the look of the mq-db site and book: **flat** (no shadows, gradients or rounded corners), a deep navy ground and **one orange**. The values come from `docs/index.html` and `docs/books/theme/custom.css` in mq-db.

## Color

| Name | Dark (default) | Light | Use |
| --- | --- | --- | --- |
| base | `#0D1220` | `#FFFFFF` | Page ground |
| surface | `#141B2D` | `#F6F6F7` | Cards, sidebar |
| raised | `#1A2338` | `#EDEDF0` | Inputs, hover |
| line | `#27314A` | `#DCDCE1` | Rules (1px) |
| ink | `#F4F4F5` | `#0A0A0B` | Body text |
| ink-dim | `#A5ADC2` | `#52525B` | Secondary text |
| ink-faint | `#7F89A3` | `#6B6B74` | Disabled, placeholders |
| **accent** | `#F97316` | `#C2410C` | Primary buttons, links, selection |
| accent-hover | `#FB923C` | `#9A3412` | Hover |
| accent-dim | `#3A1D08` | `#FFEDD5` | Faint accent surfaces |
| ok / info | `#86D6AA` / `#7DD3FC` | `#0F766E` / `#0369A1` | Success, information (same as the string and number colors) |
| error | a red distinct from the accent | | Errors |

Each token is one `light-dark()` pair in `app.css`, and the theme only sets `color-scheme`. Text on the accent is `on-accent`: navy on the dark theme, white on the light one, where navy would not have enough contrast.

Use the accent for **one role per screen** (the primary action and the current position). Never rely on color alone for state: add text or a symbol.

## Shape

- Corner radius is 0. No shadows. Separators are 1px `line`.
- Spacing is in multiples of 4px. Type is `JetBrains Mono` for headings, IDs, numbers and code, and the system sans-serif for body text.

## Logo

The mark is a quire: a stack of three sheets seen at an angle, in the one orange, with a navy M on the top sheet. The lower sheets fade (75% and 45% opacity) to give depth. It sits on a navy square with sharp corners so it reads on both light and dark pages. The file is `internal/console/ui/public/logo.svg` (32 × 32 viewBox). It is used for the favicon, the console header and the README.

## Scope (implemented in `internal/console/ui`)

- Sign-up and login (with MFA), email verification, the database list and detail (state, operation progress, size, daily usage), a SQL editor with completion and syntax highlighting, document upload, tokens, organization and members, MFA setup and plan usage.
- A React + TypeScript app (Vite, React Router, TanStack Query). `make console` builds it into `internal/console/web`, which the binary embeds (`go:embed`). The API is `/v1` on the same origin.

Implementation notes: React builds the DOM from text nodes only (no `dangerouslySetInnerHTML`; a Go test scans the source for it). The CSP is `default-src 'none'` (Google Fonts is the one outside origin, for the Sora of the wordmark and page titles, which are in the accent colour; the API reference does the same), so inline scripts and `style` attributes in markup are not allowed (React sets styles through the CSSOM, which is). The session's token is in an `HttpOnly` cookie, out of reach of scripts; `sessionStorage` keeps the ID of the session the tab uses (gone when the tab closes). MFA setup draws a QR code with `qrcode-generator` (MIT), and also shows the secret and the `otpauth://` URI. Data comes through TanStack Query; reads that count against the monthly query allowance use keys starting with `"sql"` so a routine refresh leaves them alone. `npm test` (in `ui/`) runs the unit and screen tests; `make console-test` adds the type check.

## Layout

- Sidebar (232px): the logo; Databases with each database under it and a square for its state; Usage; the settings screens (`/settings/account`, `/settings/tokens`, `/orgs/{id}/settings/organization`). An organization's screens (databases, usage, its settings) live under `/orgs/{id}`; Below 900px it folds into a bar with a Menu button.
- Top bar (56px): breadcrumbs on the left; API reference, Status and the account menu on the right.
- Footer: one quiet line (version, Documentation, GitHub) at the foot of every screen, at the bottom even when the screen is short.
- Width: the screen takes the whole window. Settings, Connect and Backups stop at 960px.
- Secondary buttons are neutral; orange is for the primary action and the current position.
- Database page: a summary (ID, size, documents, version) above its tabs: Overview (what the documents hold: block kinds, code languages, tags, largest documents), Search, Query, Documents, Insights, Branches, Backups, Connect, Settings. On a narrow screen the bar scrolls. The open tab is in the address (`#documents`). The per-day chart is on Usage.
- Query: the editor, with the tables, saved queries and history beside it. An open saved query is named above the editor with who sees it, and is in the address (`?saved=`); a link opens it and never runs it. What is shared is chosen in a dialog that says who will see it, private by default.
- Documents: a filterable folder tree beside the open document (one of them at a time below 900px), whose path is in the address. The document is laid out from the stored blocks (`lib/document.ts`), at most 76 characters wide. mq-db does not keep the source Markdown, so there is no editor.
- Settings are rows (`Setting` in `components/ui.tsx`): the name and what it does on the left, the control on the right. Several rows share a card.
- What an action led to shows as a toast at the foot of the screen, so it is seen however far down the button was. Success goes away by itself; an error stays until dismissed.
- Go to… (⌘K, Ctrl+K) jumps to a database, a section or a screen.
- The old paths (`/tokens`, `/organization`, `/security`) redirect to the settings screens.
- Inputs: checkboxes, dropdowns and the upload drop zone have their own look, with the same colors and square corners as other controls. The focus ring is a 2px accent outline, and fields are spaced so rings do not overlap a neighbor.
