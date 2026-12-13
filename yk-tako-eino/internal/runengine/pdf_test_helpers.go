package runengine

import (
	"bytes"
	"fmt"
	"strings"
)

// PDF 测试构造助手：media_send_test 的伪造回执用例需要；实现与 nettools/pdftext_test 同源。

func buildIdentityPDF(text string) []byte {
	runes := []rune(text)
	var hex strings.Builder
	var bf strings.Builder
	const chunk = 100
	for start := 0; start < len(runes); start += chunk {
		end := start + chunk
		if end > len(runes) {
			end = len(runes)
		}
		fmt.Fprintf(&bf, "%d beginbfchar\n", end-start)
		for i := start; i < end; i++ {
			cid := i + 1
			fmt.Fprintf(&hex, "%04X", cid)
			r := runes[i]
			if r > 0xFFFF {
				hi := 0xD800 + ((r - 0x10000) >> 10)
				lo := 0xDC00 + ((r - 0x10000) & 0x3FF)
				fmt.Fprintf(&bf, "<%04X> <%04X%04X>\n", cid, hi, lo)
				continue
			}
			fmt.Fprintf(&bf, "<%04X> <%04X>\n", cid, r)
		}
		bf.WriteString("endbfchar\n")
	}
	cmap := "/CIDInit /ProcSet findresource begin\n" +
		"12 dict begin\n" +
		"begincmap\n" +
		"/CIDSystemInfo << /Registry (A8) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /A8 def\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n" +
		bf.String() +
		"endcmap\n" +
		"CMapName currentdict /CMap defineresource pop\n" +
		"end end\n"
	content := "BT /F1 12 Tf <" + hex.String() + "> Tj ET"

	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, 7)
	writeObj := func(n int, body string) {
		offsets[n] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	writeStream := func(n int, payload string) {
		writeObj(n, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(payload), payload))
	}
	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 6 0 R >> >> >>")
	writeStream(4, content)
	writeStream(5, cmap)
	writeObj(6, "<< /Type /Font /Subtype /Type0 /BaseFont /Receipt /Encoding /Identity-H /ToUnicode 5 0 R /FirstChar 32 /LastChar 126 >>")
	xrefAt := b.Len()
	b.WriteString("xref\n0 7\n0000000000 65535 f \n")
	for n := 1; n <= 6; n++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[n])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefAt)
	return b.Bytes()
}

func pdfTextStream(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\\', '(', ')':
			b.WriteByte('\\')
		}
		b.WriteByte(text[i])
	}
	return "BT\n/F1 12 Tf\n72 720 Td\n(" + b.String() + ") Tj\nET"
}

func buildTestPDF(streams []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	writeObj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets)-1, body)
	}
	kids := make([]string, len(streams))
	for i := range streams {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	writeObj("<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(streams)))
	writeObj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	for i, stream := range streams {
		contentNum := 5 + 2*i
		writeObj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 3 0 R >> >> >>", contentNum))
		payload := stream + "\n"
		writeObj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(payload), payload))
	}
	xrefAt := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n", len(offsets))
	b.WriteString("0000000000 65535 f \n")
	for i := 1; i < len(offsets); i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xrefAt)
	return b.Bytes()
}
