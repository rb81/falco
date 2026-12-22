// This file writes PPTX output with a bounded fixed-profile writer on
// archive/zip and encoding/xml — no dependency (pptx-go was reviewed and
// rejected for adoption). The profile is 16:9 content-only slides: a title
// shape and stacked text shapes for headings, paragraphs, bullets (as "• "
// lines) and tables (as " | " rows). A presentation input is its native
// format; a narrative projects one slide per heading section. Content that
// does not fit a slide is refused, never shrunk or cut. Real-application
// opening checks remain an owner-run gate.
package documents

import (
	"fmt"
	"strings"
)

// Slide geometry in EMU (914400 per inch), 16:9.
const (
	pptSlideCX = 12192000
	pptSlideCY = 6858000
	pptMarginX = 457200  // 0.5 in
	pptTextCX  = 11277600 // 12.33 in
	pptTitleY  = 274638  // 0.3 in
	pptTitleCY = 822960  // 0.9 in
	pptBodyY   = 1371600 // 1.5 in
	pptLineCY  = 274320  // 0.3 in per text line
	pptFitBottom = 6400800 // 7.0 in: content must end above this
	pptCharsPerLine = 95    // at 18pt across the text width
)

// generatePPTX writes a presentation as a PPTX package in the fixed profile.
func generatePPTX(p *Presentation) ([]byte, error) {
	slides := make([]string, len(p.Slides))
	for i, slide := range p.Slides {
		xml, err := slideXML(p, i, slide)
		if err != nil {
			return nil, err
		}
		slides[i] = xml
	}
	parts := [][2]string{
		{"[Content_Types].xml", pptContentTypes(len(slides))},
		{"_rels/.rels", pptRels},
		{"ppt/presentation.xml", pptPresentationXML(len(slides))},
		{"ppt/_rels/presentation.xml.rels", pptPresentationRels(len(slides))},
		{"ppt/slideMasters/slideMaster1.xml", pptSlideMasterXML},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", pptSlideMasterRels},
		{"ppt/slideLayouts/slideLayout1.xml", pptSlideLayoutXML},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", pptSlideLayoutRels},
		{"ppt/theme/theme1.xml", pptThemeXML},
	}
	for i, slide := range slides {
		name := fmt.Sprintf("ppt/slides/slide%d.xml", i+1)
		parts = append(parts, [2]string{name, slide})
		parts = append(parts, [2]string{fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", i+1), pptSlideRels})
	}
	return zipPackage(parts)
}

// slideXML builds one slide: the deck title on the first slide, then the
// slide's blocks as stacked text shapes. Content that would run past the
// bottom of the slide is refused with the slide named.
func slideXML(p *Presentation, index int, slide Slide) (string, error) {
	type shape struct {
		y, cy  int
		sz     int // font size in hundredths of a point
		bold   bool
		paras  []string
	}
	var shapes []shape
	y := pptBodyY
	if index == 0 && p.Title != "" {
		shapes = append(shapes, shape{y: pptTitleY, cy: pptTitleCY, sz: 3200, bold: true, paras: []string{p.Title}})
	}
	addText := func(text string, sz int, bold bool) error {
		lines := len(text)/pptCharsPerLine + 1
		cy := lines * pptLineCY
		if y+cy > pptFitBottom {
			return &FieldError{Field: fmt.Sprintf("presentation.slides[%d]", index), Problem: "the content does not fit on the slide; shorten it or split it into more slides"}
		}
		shapes = append(shapes, shape{y: y, cy: cy, sz: sz, bold: bold, paras: []string{text}})
		y += cy
		return nil
	}
	for _, block := range slide.Blocks {
		switch block.Type {
		case BlockTitle:
			if err := addText(block.Text, 2800, true); err != nil {
				return "", err
			}
		case BlockParagraph:
			if err := addText(block.Text, 1800, false); err != nil {
				return "", err
			}
		case BlockBullets:
			var paras []string
			lines := 0
			for _, bullet := range block.Bullets {
				paras = append(paras, "• "+bullet)
				lines += len(bullet)/pptCharsPerLine + 1
			}
			cy := lines * pptLineCY
			if y+cy > pptFitBottom {
				return "", &FieldError{Field: fmt.Sprintf("presentation.slides[%d]", index), Problem: "the content does not fit on the slide; shorten it or split it into more slides"}
			}
			shapes = append(shapes, shape{y: y, cy: cy, sz: 1800, paras: paras})
			y += cy
		case BlockTable:
			var paras []string
			for _, row := range block.Table {
				paras = append(paras, strings.Join(row, " | "))
			}
			cy := len(paras) * pptLineCY
			if y+cy > pptFitBottom {
				return "", &FieldError{Field: fmt.Sprintf("presentation.slides[%d]", index), Problem: "the content does not fit on the slide; shorten it or split it into more slides"}
			}
			shapes = append(shapes, shape{y: y, cy: cy, sz: 1400, paras: paras})
			y += cy
		}
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>`)
	b.WriteString(`<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`)
	for i, s := range shapes {
		fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Text %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr>`, i+2, i+1)
		fmt.Fprintf(&b, `<p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr>`, pptMarginX, s.y, pptTextCX, s.cy)
		b.WriteString(`<p:txBody><a:bodyPr wrap="square"/><a:lstStyle/>`)
		for _, para := range s.paras {
			bold := ""
			if s.bold {
				bold = ` b="1"`
			}
			fmt.Fprintf(&b, `<a:p><a:r><a:rPr lang="en-US" sz="%d"%s dirty="0"/><a:t>%s</a:t></a:r></a:p>`, s.sz, bold, xmlEscape(para))
		}
		b.WriteString(`</p:txBody></p:sp>`)
	}
	b.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	return b.String(), nil
}

// narrativeToPPTX projects narrative content to slides: one slide per Markdown
// heading section (rule heading-sections), or a single slide for plain text.
// The projected deck is validated against the presentation limits before
// generation, so oversized projections are refused with field errors.
func narrativeToPPTX(n *Narrative) (Result, error) {
	var pres *Presentation
	if n.Format == FormatMarkdown {
		pres = markdownToPresentation(n.Content)
	} else {
		pres = &Presentation{Slides: []Slide{{Blocks: textBlocksToSlide(textBlocks(n.Content))}}}
	}
	if err := Validate(Input{Presentation: pres}); err != nil {
		return Result{}, err
	}
	data, err := generatePPTX(pres)
	if err != nil {
		return Result{}, err
	}
	return Result{Format: FormatPPTX, Fidelity: FidelityProjected, Rule: "heading-sections",
		Warnings: []string{"fixed-profile PPTX: one slide per heading section, text and tables only; no styling, images, transitions or layout are preserved"}, Bytes: data}, nil
}

// markdownToPresentation builds a deck with one slide per heading section.
// Content before the first heading forms its own slide.
func markdownToPresentation(content string) *Presentation {
	blocks := parseMarkdownBlocks(content)
	pres := &Presentation{}
	var current *Slide
	flush := func() {
		if current != nil && len(current.Blocks) > 0 {
			pres.Slides = append(pres.Slides, *current)
		}
	}
	for _, block := range blocks {
		if strings.HasPrefix(block.kind, "h") {
			flush()
			current = &Slide{Blocks: []Block{{Type: BlockTitle, Text: block.text}}}
			continue
		}
		if current == nil {
			current = &Slide{}
		}
		current.Blocks = append(current.Blocks, mdBlockToBlock(block))
	}
	flush()
	if len(pres.Slides) == 0 {
		pres.Slides = []Slide{{Blocks: []Block{{Type: BlockParagraph, Text: content}}}}
	}
	return pres
}

// mdBlockToBlock maps a parsed Markdown block to a slide block.
func mdBlockToBlock(block mdBlock) Block {
	switch block.kind {
	case "bullets":
		return Block{Type: BlockBullets, Bullets: block.bullets}
	case "table":
		return Block{Type: BlockTable, Table: block.table}
	default:
		return Block{Type: BlockParagraph, Text: block.text}
	}
}

// textBlocksToSlide maps plain-text paragraph blocks to slide blocks.
func textBlocksToSlide(blocks []mdBlock) []Block {
	out := make([]Block, 0, len(blocks))
	for _, block := range blocks {
		out = append(out, mdBlockToBlock(block))
	}
	return out
}

// Fixed package parts for the PPTX writer.
const pptRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>`

const pptSlideMasterXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldMaster xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr></p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/><p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`

const pptSlideMasterRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="../theme/theme1.xml"/></Relationships>`

const pptSlideLayoutXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" type="blank" preserve="1"><p:cSld name="Blank"><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`

const pptSlideLayoutRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`

const pptSlideRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/></Relationships>`

const pptThemeXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Falco"><a:themeElements><a:clrScheme name="Falco"><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="1F1F1F"/></a:dk2><a:lt2><a:srgbClr val="F2F2F2"/></a:lt2><a:accent1><a:srgbClr val="4472C4"/></a:accent1><a:accent2><a:srgbClr val="ED7D31"/></a:accent2><a:accent3><a:srgbClr val="A5A5A5"/></a:accent3><a:accent4><a:srgbClr val="FFC000"/></a:accent4><a:accent5><a:srgbClr val="5B9BD5"/></a:accent5><a:accent6><a:srgbClr val="70AD47"/></a:accent6><a:hlink><a:srgbClr val="0563C1"/></a:hlink><a:folHlink><a:srgbClr val="954F72"/></a:folHlink></a:clrScheme><a:fontScheme name="Falco"><a:majorFont><a:latin typeface="DejaVu Sans"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="DejaVu Sans"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme><a:fmtScheme name="Falco"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst><a:lnStyleLst><a:ln w="6350"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="12700"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="19050"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst><a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst><a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`

// pptContentTypes builds the content-types part for a deck of n slides.
func pptContentTypes(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>`)
	b.WriteString(`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, i)
	}
	b.WriteString(`</Types>`)
	return b.String()
}

// pptPresentationXML builds the presentation part listing master and slides.
func pptPresentationXML(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<p:sldId id="%d" r:id="rId%d"/>`, 255+i, i+1)
	}
	b.WriteString(`</p:sldIdLst><p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`)
	return b.String()
}

// pptPresentationRels builds the presentation relationships part.
func pptPresentationRels(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, i+1, i)
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}
