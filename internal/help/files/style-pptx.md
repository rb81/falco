# PPTX style guide

A Markdown narrative becomes a deck with **one slide per heading section**
(rule `heading-sections`); plain text becomes a single slide. Presentation
input to PPTX is its native format, full fidelity. Workbook input has no PPTX
projection and is refused.

## Slides

- Minimal 16:9 packages; slides use the layout's **title and body placeholders**,
  so Outline view and screen readers work.
- Inline bold, italic, code and strikethrough render as styled runs; links are
  real hyperlinks (only `http`, `https` and `mailto` destinations); bullets
  are real list bullets and ordered lists keep their numbers.
- Tables become real table objects up to **10 columns** (content-weighted grid,
  filled bold header, banded rows in the same phase as the other formats —
  even body rows, thin borders). Wider tables fall back to aligned text
  lines.
- **Slide overflow is refused, never shrunk or cut**: the fit is an estimate
  from the content, and content the estimate says will not fit the 16:9 slide
  comes back as an error; split the section and call again.

## Theme

`theme: "default"` or `"plain"`. Deck type scale: title 32, slide title 28,
slide body 18, slide tables 12 points.
