package answerevidence

// RepositoryRules configures shorthand for a single deployment. Use lower-case
// names and terms. The zero value recognizes explicit GitHub URLs only.
// ReleaseAliases maps a repository leaf to alternative platform terms that
// must occur alongside Product. A named owner always takes precedence.
type RepositoryRules struct {
	Product           string
	ReleaseAliases    map[string][]string
	IntegrationSuffix string
	RepositoryHints   []string
}

// DefaultRepositoryRules returns independent settings for the legacy entry points.
func DefaultRepositoryRules() RepositoryRules {
	return RepositoryRules{
		Product: "octo",
		ReleaseAliases: map[string][]string{
			"octo-android": {"android", "安卓"},
			"octo-web":     {"web", "网页", "网站"},
		},
		IntegrationSuffix: "-channel-octo",
		RepositoryHints:   []string{"channel-octo", "octo-channel"},
	}
}
