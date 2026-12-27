package quality

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"gorm.io/gorm"
)

// QualityReviewQuery executes the QualityReviewQuery operation on Service.
func (s *Service) QualityReviewQuery(ctx context.Context, scope *shared.QualityScope) *gorm.DB {
	return s.DB.WithContext(ctx).Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND channel_id = ? AND scope_id = ?", scope.TenantID, scope.ChannelID, scope.ID)
}

// QualityGroupKey implements the QualityGroupKey operation.
func QualityGroupKey(scope *shared.QualityScope, row shared.QualityRow) string {
	libraries := slices.Clone(row.Libraries)
	sort.Strings(libraries)
	return shared.Digest(scope.ID, scope.ChannelID, QualityQuestionKey(row.Question), strings.Join(libraries, ","))
}

// QualityBigrams implements the QualityBigrams operation.
func QualityBigrams(s string) map[string]bool {
	runes := make([]rune, 0, len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			runes = append(runes, r)
		}
	}
	out := map[string]bool{}
	for i := 1; i < len(runes); i++ {
		out[string(runes[i-1:i+1])] = true
	}
	return out
}

// SimilarQualityGroups implements the SimilarQualityGroups operation.
func SimilarQualityGroups(groups []shared.QualityGroup) []shared.QualityPair {
	pairs := []shared.QualityPair{}
	features := make([]map[string]bool, len(groups))
	for i, group := range groups {
		features[i] = QualityBigrams(group.Question)
	}
	for i, a := range groups {
		seen := features[i]
		if len(seen) < 3 {
			continue
		}
		for j := i + 1; j < len(groups) && len(pairs) < 12; j++ {
			b := groups[j]
			if !SameQualityLibraries(a.Libraries, b.Libraries) {
				continue
			}
			sharedCount := 0
			for feature := range features[j] {
				if seen[feature] {
					sharedCount++
				}
			}
			if sharedCount >= 3 && sharedCount*100 >= (len(seen)+len(features[j])-sharedCount)*55 {
				pairs = append(pairs, shared.QualityPair{A: a, B: b})
			}
		}
	}
	return pairs
}

// QualityBuckets implements the QualityBuckets operation.
func QualityBuckets(counts map[string]int, chronologic bool) []shared.QualityBucket {
	rows := make([]shared.QualityBucket, 0, len(counts))
	for key, value := range counts {
		rows = append(rows, shared.QualityBucket{Label: key, Count: value})
	}
	sort.Slice(rows, func(i, j int) bool {
		if chronologic || rows[i].Count == rows[j].Count {
			return rows[i].Label < rows[j].Label
		}
		return rows[i].Count > rows[j].Count
	})
	return rows
}

func qualityDisposition(row shared.QualityRow) string {
	if row.Review == nil {
		return ""
	}
	return row.Review.Disposition
}

// IsQualityDeleted implements the IsQualityDeleted operation.
func IsQualityDeleted(row shared.QualityRow) bool { return qualityDisposition(row) == "deleted" }

// IsQualityTrashed implements the IsQualityTrashed operation.
func IsQualityTrashed(row shared.QualityRow) bool { return qualityDisposition(row) == "trash" }

// IsQualityArchived implements the IsQualityArchived operation.
func IsQualityArchived(row shared.QualityRow) bool { return qualityDisposition(row) == "archived" }

// IsQualityDismissed implements the IsQualityDismissed operation.
func IsQualityDismissed(row shared.QualityRow) bool {
	return qualityDisposition(row) == "dismiss" && (row.Review == nil || row.Review.IssueID == "")
}

// IsQualityWatching implements the IsQualityWatching operation.
func IsQualityWatching(row shared.QualityRow) bool {
	return qualityDisposition(row) == "watch" && (row.Review == nil || row.Review.IssueID == "")
}

// IsQualitySeen implements the IsQualitySeen operation.
func IsQualitySeen(row shared.QualityRow) bool {
	return qualityDisposition(row) == "seen" && (row.Review == nil || row.Review.IssueID == "")
}

// IsQualityLinked implements the IsQualityLinked operation.
func IsQualityLinked(row shared.QualityRow) bool {
	if IsQualityDeleted(row) || IsQualityTrashed(row) || IsQualityArchived(row) {
		return false
	}
	return row.Review != nil && row.Review.IssueID != ""
}

// IsQualityDone implements the IsQualityDone operation.
func IsQualityDone(row shared.QualityRow) bool {
	if IsQualityDeleted(row) || IsQualityTrashed(row) || IsQualityArchived(row) {
		return false
	}
	return IsQualityLinked(row) || IsQualitySeen(row) || IsQualityDismissed(row)
}

// IsQualityActive implements the IsQualityActive operation.
func IsQualityActive(row shared.QualityRow) bool {
	if IsQualityDeleted(row) || IsQualityTrashed(row) || IsQualityArchived(row) {
		return false
	}
	if row.Review != nil && (row.Review.Disposition != "" || row.Review.IssueID != "") {
		return false
	}
	return true
}

// QualityCategoryCounts implements the QualityCategoryCounts operation.
func QualityCategoryCounts(rows []shared.QualityRow) map[string]int {
	counts := map[string]int{
		"attention":   0,
		"all":         0,
		"process":     0,
		"repeated":    0,
		"abnormal":    0,
		"unavailable": 0,
		"dm":          0,
		"watch":       0,
		"dismiss":     0,
		"uncertain":   0,
		"watching":    0,
		"linked":      0,
		"dismissed":   0,
		"done":        0,
		"archived":    0,
		"trash":       0,
	}
	for _, row := range rows {
		if IsQualityDeleted(row) {
			continue
		}
		if IsQualityTrashed(row) {
			counts["trash"]++
			continue
		}
		if IsQualityArchived(row) {
			counts["archived"]++
			continue
		}
		if IsQualityLinked(row) {
			counts["linked"]++
		}
		if IsQualityDismissed(row) {
			counts["dismissed"]++
		}
		if IsQualityWatching(row) {
			counts["watching"]++
		}
		if IsQualityDone(row) {
			counts["done"]++
		}
		if !IsQualityActive(row) {
			continue
		}
		counts["all"]++
		if row.SourceType == "dm" {
			counts["dm"]++
		}
		if QualityMatchesV3(row, "attention") {
			counts["attention"]++
		}
		if QualityMatchesV3(row, "process") {
			counts["process"]++
		}
		if QualityMatchesV3(row, "repeated") {
			counts["repeated"]++
		}
		if QualityMatchesV3(row, "abnormal") {
			counts["abnormal"]++
		}
		if QualityMatchesV3(row, "unavailable") {
			counts["unavailable"]++
		}
		if QualityMatchesV3(row, "watch") {
			counts["watch"]++
		}
		if QualityMatchesV3(row, "dismiss") {
			counts["dismiss"]++
		}
		if QualityMatchesV3(row, "uncertain") {
			counts["uncertain"]++
		}
	}
	return counts
}

// QualityStats implements the QualityStats operation.
func QualityStats(rows []shared.QualityRow) shared.QualityStatistics {
	stats := shared.QualityStatistics{Groups: []shared.QualityGroup{}}
	people := map[string]bool{}
	topics, days := map[string]int{}, map[string]int{}
	groups := map[string]*shared.QualityGroup{}
	for _, row := range rows {
		if IsQualityDeleted(row) || IsQualityTrashed(row) || IsQualityArchived(row) {
			continue
		}
		stats.Questions++
		people[row.UserID] = true
		day := row.CreatedAt.In(time.FixedZone("Asia/Shanghai", 8*3600)).Format("2006-01-02")
		days[day]++
		if row.Review != nil && row.Review.State == "done" {
			stats.Reviewed++
		}
		if IsQualityDismissed(row) {
			continue
		}
		group := groups[row.GroupKey]
		if group == nil {
			group = &shared.QualityGroup{
				ID: row.GroupKey, Question: shared.LimitQualityText(row.Question, 150),
				Example: row.ID, Libraries: row.Libraries, People: map[string]bool{},
			}
			groups[row.GroupKey] = group
		}
		group.Count++
		group.People[row.UserID] = true
		if row.Outcome == "suspected_gap" {
			group.Gaps++
		}
		if row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning" {
			stats.Failed++
		}
		if row.UnavailableSources > 0 {
			stats.Unavailable++
		}
		if QualityMatches(row, "attention") {
			stats.NeedsReview++
		}
		if row.Review != nil && row.Review.Topic != "" {
			topics[row.Review.Topic]++
		}
	}
	for _, group := range groups {
		group.Users = len(group.People)
		stats.Groups = append(stats.Groups, *group)
	}
	sort.Slice(stats.Groups, func(i, j int) bool {
		a, b := stats.Groups[i], stats.Groups[j]
		if a.Count == b.Count {
			return a.ID < b.ID
		}
		return a.Count > b.Count
	})
	stats.Users = len(people)
	stats.Topics, stats.Days = QualityBuckets(topics, false), QualityBuckets(days, true)
	stats.Groups = stats.Groups[:min(len(stats.Groups), 80)]
	stats.Similar = SimilarQualityGroups(stats.Groups[:min(len(stats.Groups), 48)])
	return stats
}

// QualityMatches implements the QualityMatches operation.
func QualityMatches(row shared.QualityRow, outcome string) bool {
	if IsQualityDeleted(row) {
		return false
	}
	switch outcome {
	case "trash":
		return IsQualityTrashed(row)
	case "archived":
		return IsQualityArchived(row)
	}
	if IsQualityTrashed(row) || IsQualityArchived(row) {
		return false
	}
	switch outcome {
	case "dismissed":
		return IsQualityDismissed(row)
	case "watching":
		return IsQualityWatching(row)
	case "seen":
		return IsQualitySeen(row)
	case "linked":
		return IsQualityLinked(row)
	case "done":
		return IsQualityDone(row)
	}
	if !IsQualityActive(row) {
		return false
	}
	review := shared.QualityReviewView{}
	if row.Review != nil {
		review = *row.Review
	}
	switch outcome {
	case "attention":
		return review.Suggestion == "process" || review.State == "failed" ||
			row.Interrupted ||
			(row.Outcome == "suspected_gap" && row.Repeats > 1) ||
			row.UnavailableSources > 0 || row.Outcome == "failed" || row.Outcome == "retrieval_warning"
	case "repeated":
		return row.Outcome == "suspected_gap" && row.Repeats > 1
	case "sources":
		return len(row.Sources) > 0
	case "unavailable":
		return row.UnavailableSources > 0
	case "failed":
		return row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning"
	case "abnormal":
		return row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning" ||
			review.State == "failed"
	case "dismiss", "watch", "uncertain", "process":
		return review.Suggestion == outcome
	case "reviewed":
		return review.State == "done"
	case "", "all":
		return true
	default:
		return true
	}
}

// CollectQuality executes the CollectQuality operation on Service.
func (s *Service) CollectQuality(
	ctx context.Context, scope *shared.QualityScope, from, to time.Time,
) ([]shared.QualityRow, bool, error) {
	pattern := `%"ScopeID":"` + scope.ID + `"%`
	cursor, err := s.QualityInbox(ctx, scope).
		Where("created_at >= ? AND created_at < ? AND authority LIKE ?", from, to, pattern).
		Order("created_at DESC, message_id DESC").Rows()
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = cursor.Close() }()
	var rows []shared.QualityRow
	const candidateLimit = 12000
	for count := 0; cursor.Next(); count++ {
		if count == candidateLimit {
			return rows, true, nil
		}
		var entry QualityInboxRow
		if err := s.DB.ScanRows(cursor, &entry); err != nil {
			return nil, false, err
		}
		if row, ok := entry.Row(scope); ok {
			row.GroupKey = QualityGroupKey(scope, row)
			rows = append(rows, row)
		}
	}
	return rows, false, cursor.Err()
}

// EnrichQuality executes the EnrichQuality operation on Service.
func (s *Service) EnrichQuality(ctx context.Context, scope *shared.QualityScope, rows []shared.QualityRow) error {
	for i := 0; i < len(rows); i += 80 {
		window := rows[i:min(i+80, len(rows))]
		ids := make([]string, 0, len(window))
		for _, row := range window {
			ids = append(ids, row.ID)
		}
		var reviews []shared.QualityReview
		if err := s.QualityReviewQuery(ctx, scope).Where("message_id IN ?", ids).Find(&reviews).Error; err != nil {
			return err
		}
		byID := make(map[string]shared.QualityReview, len(reviews))
		for _, review := range reviews {
			byID[review.MessageID] = review
		}
		for j := range window {
			if review, ok := byID[window[j].ID]; ok && (review.LibraryID == "" || scope.Permits(review.LibraryID)) {
				view := review.View()
				window[j].Review = &view
				if review.GroupID != "" {
					window[j].GroupKey = review.GroupID
				}
			}
		}
		if err := s.MarkUnavailableQualitySources(ctx, scope.TenantID, window); err != nil {
			return err
		}
	}
	return nil
}
