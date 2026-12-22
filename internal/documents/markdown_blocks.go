// This file parses Markdown content into typed blocks for the DOCX and PPTX
// narrative projections. It recognizes ATX headings (# to ###), bullet lists
// (- item), pipe tables (via the table parser) and paragraphs; anything else
// is kept as paragraph text, so nothing is dropped silently.
package documents

import "strings"

// mdBlock is one parsed Markdown block.
type mdBlock struct {
	kind    string // "h1", "h2", "h3", "para", "bullets", "table"
	text    string
	bullets []string
	table   [][]string
}

// parseMarkdownBlocks splits Markdown content into blocks. Consecutive plain
// lines join into one paragraph; bullet lines group into one bullets block;
// pipe tables become table blocks.
func parseMarkdownBlocks(content string) []mdBlock {
	lines := strings.Split(content, "\n")
	var blocks []mdBlock
	for i := 0; i < len(lines); {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			i++
		case isHeading(trimmed):
			level, text := headingLevel(trimmed)
			blocks = append(blocks, mdBlock{kind: "h" + string(rune('0'+level)), text: text})
			i++
		case isTableRow(line) && i+1 < len(lines) && isSeparatorRow(lines[i+1]):
			rows := [][]string{splitTableRow(line)}
			i += 2
			for i < len(lines) && isTableRow(lines[i]) {
				rows = append(rows, splitTableRow(lines[i]))
				i++
			}
			blocks = append(blocks, mdBlock{kind: "table", table: rows})
		case strings.HasPrefix(trimmed, "- "):
			var bullets []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "- ") {
				bullets = append(bullets, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i]), "- ")))
				i++
			}
			blocks = append(blocks, mdBlock{kind: "bullets", bullets: bullets})
		default:
			var para []string
			for i < len(lines) {
				l := strings.TrimSpace(lines[i])
				if l == "" || isHeading(l) || strings.HasPrefix(l, "- ") ||
					(isTableRow(lines[i]) && i+1 < len(lines) && isSeparatorRow(lines[i+1])) {
					break
				}
				para = append(para, l)
				i++
			}
			blocks = append(blocks, mdBlock{kind: "para", text: strings.Join(para, " ")})
		}
	}
	return blocks
}

// isHeading reports whether a trimmed line is an ATX heading of level 1-3.
func isHeading(line string) bool {
	level, _ := headingLevel(line)
	return level > 0
}

// headingLevel returns the level (1-3) and text of an ATX heading line.
func headingLevel(line string) (int, string) {
	level := 0
	for level < len(line) && level < 3 && line[level] == '#' {
		level++
	}
	if level == 0 || level >= len(line) || line[level] != ' ' {
		return 0, ""
	}
	return level, strings.TrimSpace(line[level+1:])
}

// textBlocks splits plain text into paragraph blocks on blank lines, for the
// text-input projections that have no Markdown structure.
func textBlocks(content string) []mdBlock {
	var blocks []mdBlock
	for _, para := range strings.Split(content, "\n\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		blocks = append(blocks, mdBlock{kind: "para", text: para})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, mdBlock{kind: "para", text: content})
	}
	return blocks
}
