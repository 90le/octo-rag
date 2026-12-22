package types

import (
	"context"
	"io"
)

// PDFPage is an untrusted excerpt from one verified, one-based PDF page.
type PDFPage struct {
	Number         int    `json:"page"`
	Text           string `json:"text,omitempty"`
	Method         string `json:"method,omitempty"`
	Problem        string `json:"problem,omitempty"`
	RenderedSHA256 string `json:"rendered_sha256,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
}

// A renderer cannot choose a source, file path or command.
type PDFRenderer func(context.Context, io.Reader, KnowledgeOriginalRef, []int) ([]PDFPage, error)

type pdfRendererKey struct{}

func WithPDFRenderer(ctx context.Context, render PDFRenderer) context.Context {
	return context.WithValue(ctx, pdfRendererKey{}, render)
}

func OriginalPDFRenderer(ctx context.Context) PDFRenderer {
	render, _ := ctx.Value(pdfRendererKey{}).(PDFRenderer)
	return render
}
