---
applyTo: "internal/web/static/**"
---
Before changing anything here, read the "Quick rules" at the top of `docs/design-language.md`, then the section for the component you touch.

- Use design tokens and the shared parts in `ui.js` and `ui-*.js`; add no raw colours, sizes or radii (`internal/web/design_test.go` enforces this).
- Keep WCAG 2.2 AA: contrast, keyboard use, visible focus, status never by colour alone.
- Update `docs/design-language.md` when the language changes.
- Check with `go test ./internal/web`.
