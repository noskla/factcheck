// Command debug is a development-only tool that runs the current extraction
// and classification on a real URL and prints what the pipeline would see.
// It is not part of the production build.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"factcheck/internal/analysis"
	"factcheck/internal/fetcher"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: debug <url>")
		os.Exit(1)
	}
	rawURL := os.Args[1]
	f := fetcher.NewFetcher(fetcher.NewNetResolver())
	doc, err := f.FetchGET(context.Background(), rawURL)
	if err != nil {
		fmt.Println("fetch error:", err)
		os.Exit(1)
	}
	fmt.Printf("status=%d contentType=%s bytes=%d\n", doc.StatusCode, doc.ContentType, len(doc.Body))

	content := analysis.ExtractContent(doc)
	fmt.Printf("extraction: method=%s title=%q textLen=%d\n", content.Method, content.Title, len([]rune(content.Text)))

	c := analysis.ClassifyPage(doc)
	fmt.Printf("classification: IsArticle=%v Reason=%q Method=%s\n", c.IsArticle, c.Reason, c.Method)
	fmt.Printf("title: %q\n", c.Title)
	fmt.Printf("content hash: %s\n", c.ContentHash)

	text := c.Text
	if text == "" {
		text = content.Text // show extracted text even when rejected
	}
	fmt.Printf("extracted text length: %d chars\n", len(text))
	fmt.Println("=== FIRST 600 CHARS (article body) ===")
	q := text
	if len(q) > 600 {
		q = q[:600]
	}
	fmt.Println(q)
	fmt.Println("=== LAST 400 CHARS ===")
	if len(text) > 400 {
		fmt.Println(text[len(text)-400:])
	} else {
		fmt.Println(text)
	}
	_ = strings.TrimSpace
}
