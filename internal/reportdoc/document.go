package reportdoc

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// pageWidth is the Word text column in twips (A4 minus the side margins).
const pageWidth = 8306

type Image struct {
	Path, Caption string
	Data          []byte
}
type Block struct {
	Kind, Text string
	Level      int
	Rows       [][]string
	// Widths are twips per header column, used by the Word export only.
	Widths []int
	Image  *Image
}
type Document struct {
	Title, Subtitle string
	Blocks          []Block
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func inline(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 16)
	inURL := false
	for i := 0; i < len(s); i++ {
		if !inURL && (strings.HasPrefix(s[i:], "http://") || strings.HasPrefix(s[i:], "https://")) {
			inURL = true
		} else if inURL {
			c := s[i]
			if c <= ' ' || c == ')' || c == ']' || c == '>' || c == '"' || c == '\'' || c == '`' || c == '|' || c >= 0x80 {
				inURL = false
			}
		}
		switch s[i] {
		case '\\':
			b.WriteString("\\\\")
		case '`':
			b.WriteString("\\`")
		case '*':
			b.WriteString("\\*")
		case '_':
			// CommonMark/GFM never parses intraword underscores as emphasis,
			// and escaping '_' inside bare URLs breaks GFM autolinks into '%5C_'.
			if inURL || (i > 0 && i+1 < len(s) && isASCIIAlnum(s[i-1]) && isASCIIAlnum(s[i+1])) {
				b.WriteByte('_')
			} else {
				b.WriteString("\\_")
			}
		case '[':
			b.WriteString("\\[")
		case ']':
			b.WriteString("\\]")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '#':
			if inURL {
				b.WriteByte('#')
			} else {
				b.WriteString("\\#")
			}
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
func Markdown(doc Document) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n%s\n\n", inline(doc.Title), inline(doc.Subtitle))
	for _, block := range doc.Blocks {
		switch block.Kind {
		case "heading":
			fmt.Fprintf(&b, "%s %s\n\n", strings.Repeat("#", max(2, min(block.Level+1, 5))), inline(strings.Join(strings.Fields(block.Text), " ")))
		case "code":
			fence := "```"
			for strings.Contains(block.Text, fence) {
				fence += "`"
			}
			fmt.Fprintf(&b, "%s\n%s\n%s\n\n", fence, block.Text, fence)
		case "table":
			rows := tableRows(block.Rows)
			if len(rows) > 1 {
				for i, row := range rows {
					cells := make([]string, len(row))
					for j, cell := range row {
						cells[j] = strings.ReplaceAll(inline(strings.Join(strings.Fields(cell), " ")), "|", "\\|")
					}
					fmt.Fprintf(&b, "| %s |\n", strings.Join(cells, " | "))
					if i == 0 {
						b.WriteString("|" + strings.Repeat(" --- |", len(row)) + "\n")
					}
				}
				b.WriteByte('\n')
			}
		case "image":
			if block.Image != nil {
				fmt.Fprintf(&b, "![%s](%s)\n\n%s\n\n", inline(block.Image.Caption), filepath.ToSlash(block.Image.Path), inline(block.Image.Caption))
			}
		default:
			fmt.Fprintf(&b, "%s\n\n", inline(block.Text))
		}
	}
	return []byte(b.String())
}

// tableRows clips and pads every row to the header's column count.
func tableRows(rows [][]string) [][]string {
	if len(rows) == 0 || len(rows[0]) == 0 {
		return nil
	}
	columns := len(rows[0])
	out := make([][]string, len(rows))
	for i, row := range rows {
		out[i] = make([]string, columns)
		copy(out[i], row)
	}
	return out
}

// tableWidths returns the twips of each header column. Widths that do not
// match the header split the Word text column evenly.
func tableWidths(block Block, columns int) []int {
	if len(block.Widths) == columns {
		return block.Widths
	}
	widths := make([]int, columns)
	for i := range widths {
		widths[i] = pageWidth / columns
	}
	widths[columns-1] += pageWidth % columns
	return widths
}

// shortColumn reports whether every body cell of a column is a short label;
// such columns read better centered in Word.
func shortColumn(rows [][]string, column int) bool {
	if len(rows) < 2 {
		return false
	}
	for _, row := range rows[1:] {
		if utf8.RuneCountInString(strings.TrimSpace(row[column])) > 6 {
			return false
		}
	}
	return true
}

func escaped(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			return '\uFFFD'
		}
		return r
	}, s)
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
func run(text string) string {
	return `<w:r><w:t xml:space="preserve">` + escaped(text) + `</w:t></w:r>`
}
func paragraph(text, style string) string {
	var b strings.Builder
	b.WriteString(`<w:p><w:pPr><w:pStyle w:val="` + style + `"/><w:wordWrap w:val="1"/></w:pPr>`)
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if i > 0 {
			b.WriteString(`<w:r><w:br/></w:r>`)
		}
		b.WriteString(run(line))
	}
	b.WriteString(`</w:p>`)
	return b.String()
}

// DOCX is emitted directly as OOXML. Production does not depend on Python,
// Pandoc, Word automation or a local office installation.
func DOCX(doc Document) ([]byte, error) {
	var body strings.Builder
	body.WriteString(paragraph(doc.Title, "Title"))
	body.WriteString(paragraph(doc.Subtitle, "Subtitle"))
	images := []Image{}
	relationships := []string{}
	for _, block := range doc.Blocks {
		switch block.Kind {
		case "heading":
			body.WriteString(paragraph(block.Text, "Heading"+strconv.Itoa(max(1, min(block.Level, 3)))))
		case "code":
			text := strings.ReplaceAll(strings.ReplaceAll(block.Text, "\r\n", "\n"), "\r", "\n")
			for _, line := range strings.Split(text, "\n") {
				body.WriteString(paragraph(line, "Code"))
			}
		case "table":
			rows := tableRows(block.Rows)
			if len(rows) < 2 {
				continue
			}
			widths := tableWidths(block, len(rows[0]))
			total := 0
			for _, width := range widths {
				total += width
			}
			body.WriteString(`<w:tbl><w:tblPr><w:tblW w:w="` + strconv.Itoa(total) + `" w:type="dxa"/><w:tblLayout w:type="fixed"/><w:tblBorders>`)
			for _, edge := range []string{"top", "left", "bottom", "right", "insideH", "insideV"} {
				body.WriteString(`<w:` + edge + ` w:val="single" w:sz="4" w:color="D9D9D9"/>`)
			}
			body.WriteString(`</w:tblBorders><w:tblCellMar><w:top w:w="110" w:type="dxa"/><w:bottom w:w="110" w:type="dxa"/><w:left w:w="120" w:type="dxa"/><w:right w:w="120" w:type="dxa"/></w:tblCellMar></w:tblPr><w:tblGrid>`)
			for _, width := range widths {
				body.WriteString(`<w:gridCol w:w="` + strconv.Itoa(width) + `"/>`)
			}
			body.WriteString(`</w:tblGrid>`)
			for i, row := range rows {
				body.WriteString(`<w:tr>`)
				if i == 0 {
					body.WriteString(`<w:trPr><w:tblHeader/></w:trPr>`)
				}
				for j, cell := range row {
					body.WriteString(`<w:tc><w:tcPr><w:tcW w:w="` + strconv.Itoa(widths[j]) + `" w:type="dxa"/><w:vAlign w:val="center"/>`)
					if i == 0 {
						body.WriteString(`<w:shd w:fill="F1F3F5"/>`)
					}
					text := paragraph(cell, "TableText")
					if i > 0 && shortColumn(rows, j) {
						text = strings.Replace(text, `<w:pPr>`, `<w:pPr><w:jc w:val="center"/>`, 1)
					}
					body.WriteString(`</w:tcPr>` + text + `</w:tc>`)
				}
				body.WriteString(`</w:tr>`)
			}
			body.WriteString(`</w:tbl>` + paragraph("", "Normal"))
		case "image":
			if block.Image == nil {
				continue
			}
			config, format, err := image.DecodeConfig(bytes.NewReader(block.Image.Data))
			if err != nil || config.Width < 1 || config.Height < 1 {
				return nil, fmt.Errorf("invalid report image %s", block.Image.Path)
			}
			ext := "png"
			if format == "jpeg" {
				ext = "jpg"
			} else if format != "png" {
				return nil, fmt.Errorf("unsupported report image format")
			}
			images = append(images, *block.Image)
			index := len(images)
			name := fmt.Sprintf("image%d.%s", index, ext)
			id := fmt.Sprintf("rImage%d", index)
			relationships = append(relationships, `<Relationship Id="`+id+`" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/`+name+`"/>`)
			width, height := float64(config.Width)*9525, float64(config.Height)*9525
			scale := min(1.0, min(5270000.0/width, 6350000.0/height))
			cx, cy := int64(width*scale), int64(height*scale)
			body.WriteString(fmt.Sprintf(`<w:p><w:pPr><w:jc w:val="center"/><w:keepNext/></w:pPr><w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0"><wp:extent cx="%d" cy="%d"/><wp:docPr id="%d" name="Evidence figure %d" descr="%s"/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic><pic:nvPicPr><pic:cNvPr id="%d" name="%s"/><pic:cNvPicPr/></pic:nvPicPr><pic:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill><pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r></w:p>`, cx, cy, index, index, escaped(block.Image.Caption), index, name, id, cx, cy))
			body.WriteString(paragraph(block.Image.Caption, "Caption"))
		default:
			body.WriteString(paragraph(block.Text, "Normal"))
		}
	}
	body.WriteString(`<w:sectPr><w:footerReference w:type="default" r:id="rFooter"/><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1440" w:right="1800" w:bottom="1440" w:left="1800" w:header="851" w:footer="992"/></w:sectPr>`)
	parts := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Default Extension="png" ContentType="image/png"/><Default Extension="jpg" ContentType="image/jpeg"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/><Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/><Override PartName="/word/footer1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml"/><Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/></Types>`,
		"_rels/.rels":         `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rDoc" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/><Relationship Id="rCore" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/></Relationships>`,
		"word/document.xml":   `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><w:body>` + body.String() + `</w:body></w:document>`,
		"word/styles.xml":     stylesXML,
		"word/footer1.xml":    `<?xml version="1.0" encoding="UTF-8"?><w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:p><w:pPr><w:jc w:val="center"/></w:pPr><w:r><w:rPr><w:sz w:val="18"/></w:rPr><w:t>Baiz 安全测试报告  ·  </w:t></w:r><w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText> PAGE </w:instrText></w:r><w:r><w:fldChar w:fldCharType="end"/></w:r></w:p></w:ftr>`,
		"docProps/core.xml":   `<?xml version="1.0" encoding="UTF-8"?><cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>` + escaped(doc.Title) + `</dc:title><dc:creator>Baiz 报告 Agent</dc:creator></cp:coreProperties>`,
	}
	parts["word/_rels/document.xml.rels"] = `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rStyles" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/><Relationship Id="rFooter" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/footer" Target="footer1.xml"/>` + strings.Join(relationships, "") + `</Relationships>`
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for name, data := range parts {
		entry, err := archive.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err = entry.Write([]byte(data)); err != nil {
			return nil, err
		}
	}
	for i, im := range images {
		_, format, _ := image.DecodeConfig(bytes.NewReader(im.Data))
		ext := "png"
		if format == "jpeg" {
			ext = "jpg"
		}
		entry, err := archive.Create(fmt.Sprintf("word/media/image%d.%s", i+1, ext))
		if err != nil {
			return nil, err
		}
		if _, err = entry.Write(im.Data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

const stylesXML = `<?xml version="1.0" encoding="UTF-8"?><w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:eastAsia="Microsoft YaHei"/><w:color w:val="000000"/><w:sz w:val="22"/><w:lang w:val="zh-CN" w:eastAsia="zh-CN"/></w:rPr></w:rPrDefault><w:pPrDefault><w:pPr><w:spacing w:after="140" w:line="320" w:lineRule="auto"/><w:widowControl/></w:pPr></w:pPrDefault></w:docDefaults><w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/></w:style><w:style w:type="paragraph" w:styleId="Title"><w:name w:val="Title"/><w:basedOn w:val="Normal"/><w:pPr><w:spacing w:after="240"/><w:keepNext/></w:pPr><w:rPr><w:b/><w:sz w:val="36"/><w:color w:val="000000"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Subtitle"><w:name w:val="Subtitle"/><w:basedOn w:val="Normal"/><w:rPr><w:sz w:val="20"/><w:color w:val="000000"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:basedOn w:val="Normal"/><w:pPr><w:keepNext/><w:keepLines/><w:spacing w:before="260" w:after="140"/><w:outlineLvl w:val="0"/></w:pPr><w:rPr><w:b/><w:sz w:val="28"/><w:color w:val="000000"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:basedOn w:val="Heading1"/><w:pPr><w:outlineLvl w:val="1"/></w:pPr><w:rPr><w:sz w:val="25"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Heading3"><w:name w:val="heading 3"/><w:basedOn w:val="Heading2"/><w:pPr><w:outlineLvl w:val="2"/></w:pPr><w:rPr><w:sz w:val="22"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Code"><w:name w:val="Code"/><w:basedOn w:val="Normal"/><w:pPr><w:spacing w:after="30" w:line="240"/><w:shd w:fill="F4F5F7"/></w:pPr><w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:eastAsia="Microsoft YaHei"/><w:sz w:val="18"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="Caption"><w:name w:val="Caption"/><w:basedOn w:val="Normal"/><w:pPr><w:jc w:val="center"/><w:spacing w:after="180"/></w:pPr><w:rPr><w:sz w:val="18"/><w:color w:val="000000"/></w:rPr></w:style><w:style w:type="paragraph" w:styleId="TableText"><w:name w:val="Table Text"/><w:basedOn w:val="Normal"/><w:pPr><w:spacing w:after="50" w:line="280"/></w:pPr><w:rPr><w:sz w:val="20"/></w:rPr></w:style></w:styles>`
