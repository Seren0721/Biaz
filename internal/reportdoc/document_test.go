package reportdoc

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureDocument() Document {
	im := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for y := 0; y < 360; y++ {
		for x := 0; x < 640; x++ {
			c := color.RGBA{243, 245, 247, 255}
			if x > 30 && x < 610 && y > 40 && y < 320 {
				c = color.RGBA{225, 231, 235, 255}
			}
			if x > 60 && x < 580 && y > 90 && y < 140 {
				c = color.RGBA{32, 67, 92, 255}
			}
			im.Set(x, y, c)
		}
	}
	var data bytes.Buffer
	_ = png.Encode(&data, im)
	return Document{Title: "合成应用 Android 客户端安全测试报告", Subtitle: "报告生成时间：2026-10-26 16:00（北京时间）", Blocks: []Block{
		{Kind: "heading", Text: "第一章 App 信息", Level: 1},
		{Kind: "table", Widths: []int{1800, 6506}, Rows: [][]string{{"项目", "内容"}, {"应用名称", "合成应用"}, {"版本", "1.0.0（versionCode 100）"}}},
		{Kind: "heading", Text: "第二章 已打通漏洞", Level: 1},
		{Kind: "table", Widths: []int{700, 2400, 700, 1500, 3006}, Rows: [][]string{{"编号", "漏洞", "等级", "触发方式", "已证实的危害"}, {"V-01", "受控入口读取测试文件", "高危", "打开已登记的测试入口", "只影响本地自有测试对象，不含复现详情。"}}},
		{Kind: "heading", Text: "第三章 漏洞详情", Level: 1},
		{Kind: "heading", Text: "3.1 V-01 受控入口读取测试文件", Level: 2},
		{Kind: "paragraph", Text: "这是仅用于导出回归的合成记录。测试材料涵盖中文、长请求和内嵌截图，不代表真实目标漏洞。"},
		{Kind: "heading", Text: "怎么打的", Level: 3},
		{Kind: "paragraph", Text: "打开已登记的测试入口，比较正常分支与变化分支，核对返回的自有测试标记。仅对记录中的设备和样本版本有效。"},
		{Kind: "code", Text: "GET /fixture?marker=synthetic-evidence HTTP/1.1\nHost: example.test\nX-Synthetic-Value: exact<&>value\n" + strings.Repeat("a", 180)},
		{Kind: "image", Image: &Image{Path: "screenshots/fixture.png", Caption: "图 1 合成测试图 仅验证图片嵌入与缩放", Data: data.Bytes()}},
		{Kind: "heading", Text: "3.2 其他已确认漏洞", Level: 2},
		{Kind: "table", Widths: []int{700, 2600, 800, 4206}, Rows: [][]string{{"编号", "漏洞", "等级", "影响面"}, {"V-02", "合成低危观察", "低危", "只影响本地自有测试对象，不含复现详情。"}, {"V-03", "合成中危观察", "中危", "影响面有明确版本与入口边界，长中文内容应自然换行。"}}},
		{Kind: "heading", Text: "第五章 免责声明", Level: 1},
		{Kind: "paragraph", Text: "本报告由安全测试工具自动生成，仅用于导出回归。"},
	}}
}
func TestDOCXContainsValidXMLAndEmbeddedEvidence(t *testing.T) {
	doc := fixtureDocument()
	raw, err := DOCX(doc)
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	parts := map[string][]byte{}
	for _, f := range z.File {
		r, e := f.Open()
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(r)
		r.Close()
		if e != nil {
			t.Fatal(e)
		}
		parts[f.Name] = b
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			d := xml.NewDecoder(bytes.NewReader(b))
			for {
				_, e := d.Token()
				if e == io.EOF {
					break
				}
				if e != nil {
					t.Fatalf("%s: %v", f.Name, e)
				}
			}
		}
	}
	if !bytes.Contains(parts["word/document.xml"], []byte("exact&lt;&amp;&gt;value")) || len(parts["word/media/image1.png"]) == 0 || !bytes.Contains(parts["word/_rels/document.xml.rels"], []byte("media/image1.png")) {
		t.Fatal("missing body or image relationship")
	}
	if !bytes.Contains(parts["word/footer1.xml"], []byte("Baiz 安全测试报告")) {
		t.Fatal("footer does not name the report", string(parts["word/footer1.xml"]))
	}
	if dir := os.Getenv("BAIZ2_REPORT_QA_DIR"); dir != "" {
		if err = os.MkdirAll(filepath.Join(dir, "screenshots"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, block := range doc.Blocks {
			if block.Image != nil {
				if e := os.WriteFile(filepath.Join(dir, "screenshots", "fixture.png"), block.Image.Data, 0600); e != nil {
					t.Fatal(e)
				}
			}
		}
		for name, b := range map[string][]byte{"report.docx": raw, "report.md": Markdown(doc)} {
			if e := os.WriteFile(filepath.Join(dir, name), b, 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
}
func TestMarkdownPreservesValuesWithoutCreatingInjectedImages(t *testing.T) {
	doc := fixtureDocument()
	doc.Blocks = append(doc.Blocks, Block{Text: "![unexpected](https://outside.test/image.png) <script>x</script>"})
	raw := string(Markdown(doc))
	if !strings.Contains(raw, "exact<&>value") || !strings.Contains(raw, "![图 1 合成测试图") || strings.Contains(raw, "![unexpected]") || strings.Contains(raw, "<script>") {
		t.Fatal(raw)
	}
	for _, want := range []string{"## 第一章 App 信息", "| 项目 | 内容 |", "| --- | --- |", "| 应用名称 | 合成应用 |", "| V-01 | 受控入口读取测试文件 | 高危 |"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("missing %q in markdown: %s", want, raw)
		}
	}
}

func TestMarkdownPreservesUnderscoresInURLsAndIdentifiers(t *testing.T) {
	doc := Document{
		Title: "链接回归",
		Blocks: []Block{
			{Kind: "paragraph", Text: "访问 http://127.0.0.1:57581/route_33f250/case/plain_control/p.html#frag_1 核对 intel_003ae458，保留 _italic_ 转义。"},
		},
	}
	raw := string(Markdown(doc))
	if !strings.Contains(raw, "http://127.0.0.1:57581/route_33f250/case/plain_control/p.html#frag_1") {
		t.Fatalf("URL underscores or fragment were mangled: %s", raw)
	}
	if !strings.Contains(raw, "intel_003ae458") {
		t.Fatalf("intraword identifier underscore was escaped: %s", raw)
	}
	if strings.Contains(raw, `route\_33f250`) || strings.Contains(raw, `plain\_control`) {
		t.Fatalf("found backslash-escaped URL underscore: %s", raw)
	}
	if !strings.Contains(raw, `\_italic\_`) {
		t.Fatalf("expected word-boundary underscore emphasis still escaped: %s", raw)
	}
}

func TestMarkdownTableEscapesCellsAndPadsRaggedRows(t *testing.T) {
	raw := string(Markdown(Document{Title: "表格", Blocks: []Block{{Kind: "table", Rows: [][]string{
		{"编号", "漏洞 | 名称", "等级"},
		{"V-01", "第一行\n第二行", "高危"},
		{"V-02", "短"},
	}}}}))
	want := "| 编号 | 漏洞 \\| 名称 | 等级 |\n| --- | --- | --- |\n| V-01 | 第一行 第二行 | 高危 |\n| V-02 | 短 |  |\n"
	if !strings.Contains(raw, want) {
		t.Fatalf("table is not GFM: %s", raw)
	}
	for _, rows := range [][][]string{nil, {{}}, {{"仅表头"}}} {
		if strings.Contains(string(Markdown(Document{Title: "空表", Blocks: []Block{{Kind: "table", Rows: rows}}})), "|") {
			t.Fatal("empty table rendered", rows)
		}
	}
}

func docxTable(t *testing.T, block Block) string {
	t.Helper()
	raw, err := DOCX(Document{Title: "表格", Blocks: []Block{block}})
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		if f.Name != "word/document.xml" {
			continue
		}
		r, _ := f.Open()
		body, _ := io.ReadAll(r)
		r.Close()
		_, table, ok := strings.Cut(string(body), "<w:tbl>")
		if !ok {
			t.Fatal("table missing from Word body")
		}
		return strings.Split(table, "</w:tbl>")[0]
	}
	t.Fatal("document.xml missing")
	return ""
}

func TestDOCXTableUsesStatedWidthsAndCentersShortColumns(t *testing.T) {
	table := docxTable(t, Block{Kind: "table", Widths: []int{700, 2400, 5206}, Rows: [][]string{
		{"编号", "漏洞", "等级"},
		{"V-01", "一个足够长的漏洞标题，不应居中", "高危"},
		{"V-02", "短标题", "低危"},
	}})
	for _, want := range []string{`<w:tblW w:w="8306" w:type="dxa"/>`, `<w:gridCol w:w="700"/>`, `<w:gridCol w:w="2400"/>`, `<w:gridCol w:w="5206"/>`} {
		if !strings.Contains(table, want) {
			t.Fatalf("missing %s in %s", want, table)
		}
	}
	rows := strings.Split(table, "<w:tr>")[1:]
	if len(rows) != 3 {
		t.Fatal(len(rows), table)
	}
	// The header stays left-aligned; a column is centered only when every body
	// cell in it is short, whatever other columns hold.
	for i, want := range []int{0, 2, 2} {
		if got := strings.Count(rows[i], `<w:jc w:val="center"/>`); got != want {
			t.Fatalf("row %d centered %d cells, want %d: %s", i, got, want, rows[i])
		}
	}
	// Widths that do not match the header fall back to an even split.
	even := docxTable(t, Block{Kind: "table", Widths: []int{700}, Rows: [][]string{{"编号", "漏洞", "等级"}, {"V-01", "短", "高危"}}})
	for _, want := range []string{`<w:tblW w:w="8306" w:type="dxa"/>`, `<w:gridCol w:w="2768"/>`, `<w:gridCol w:w="2770"/>`} {
		if !strings.Contains(even, want) {
			t.Fatalf("missing %s in %s", want, even)
		}
	}
}

func TestDOCXCodeNormalizesProtocolLineEndings(t *testing.T) {
	raw, err := DOCX(Document{Title: "HTTP evidence", Blocks: []Block{{Kind: "code", Text: "GET / HTTP/1.1\r\nHost: fixture.test\r\n\r\nexact-original-value"}}})
	if err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		if f.Name != "word/document.xml" {
			continue
		}
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		r.Close()
		if bytes.Contains(b, []byte("&#xD;")) || !bytes.Contains(b, []byte("exact-original-value")) {
			t.Fatal("CRLF became extra Word breaks")
		}
	}
}
