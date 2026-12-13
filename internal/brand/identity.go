// Package brand holds the product identity used in user-facing text and
// outbound requests. Protocol identifiers, storage paths and third-party
// provider names stay with their respective integrations.
package brand

// Product names are shared by user-facing responses and integrations.
const (
	Name          = "Octo"
	ChineseName   = "业问 " + Name
	Vendor        = "Miaozhen"
	ChineseVendor = "秒针"
	Lite          = Name + " Lite"
	RepositoryURL = "https://github.com/90le/octo-weknora"

	// UserAgent keeps the existing integration version independent of releases.
	UserAgent = Name + "/1.0"
)
