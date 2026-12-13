package types

// The builtin attribute source models the image fields every gallery has —
// caption, OCR text, source page, timestamps and the chunk enabled flag —
// so the gallery can render its filters, search and sort controls from one
// contract. The repository resolves page numbers from image attributes or
// a legacy PDF locator before sorting.
//
// Defaults are deliberately useful out of the box: caption and ocr_text are
// searchable, pages and timestamps sortable, and the enabled flag filterable.
// Every flag can be overridden per tier (system / KB / user) at runtime
// without touching this file.
func init() {
	RegisterGalleryAttrSource("builtin", func(string) []GalleryAttrDef {
		return []GalleryAttrDef{
			{
				Name:        "caption",
				Type:        "text",
				Label:       "Caption",
				Description: "The model-generated description of the image.",
				Usage:       GalleryUsage{InSearchField: true, InSortField: true},
			},
			{
				Name:        "ocr_text",
				Type:        "text",
				Label:       "OCR text",
				Description: "Text extracted from the image by OCR.",
				Usage:       GalleryUsage{InSearchField: true},
			},
			{
				Name:  "page",
				Type:  "number",
				Label: "Document page",
				Description: "Group images by document and sort by PDF page. " +
					"Images without a page number appear last in each document.",
				Usage: GalleryUsage{InSortField: true},
			},
			{
				Name:  "created_at",
				Type:  "date",
				Label: "Created at",
				Usage: GalleryUsage{InSortField: true},
			},
			{
				Name:  "updated_at",
				Type:  "date",
				Label: "Updated at",
				Usage: GalleryUsage{InSortField: true},
			},
			{
				Name:  "is_enabled",
				Type:  "presence",
				Label: "Enabled",
				Values: []GalleryAttrValue{
					{Value: "true", Label: "Enabled"},
					{Value: "false", Label: "Disabled"},
				},
				Usage: GalleryUsage{InFilter: true},
			},
		}
	})
}
