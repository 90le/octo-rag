package types

import (
	"os"
	"strconv"
	"time"
)

// ArtifactRetentionDays controls the retention window for ordinary new outputs.
// Expiry never extends an existing IM resend authorization.
func ArtifactRetentionDays() int {
	n, err := strconv.Atoi(os.Getenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS"))
	if err != nil || n < 1 || n > 3650 {
		return 30
	}
	return n
}

// ArtifactExpiryNoticeDays returns the pre-expiry warning window (clamped to
// the configured retention period) for un-favorited artifacts.
func ArtifactExpiryNoticeDays() int {
	maxDays := ArtifactRetentionDays()
	n, err := strconv.Atoi(os.Getenv("OCTO_RAG_ARTIFACT_EXPIRY_NOTICE_DAYS"))
	if err != nil || n < 1 {
		n = 7
	}
	if n > maxDays {
		return maxDays
	}
	return n
}

// ArtifactCenterFilter is opt-in so existing clients keep their exact response.
type ArtifactCenterFilter struct {
	Task, AgentID, DeliveryState string
	From, To                     time.Time
	Favorite                     bool
	Anchor                       *ArtifactCoordinate
}

// ArtifactCoordinate is the same address used by the authorized download.
type ArtifactCoordinate struct {
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id"`
	Index     int    `json:"index"`
}

// ArtifactFavorite is scoped to a Web identity and the stable artifact position.
// Replacing a message's rows changes the row UUID, not the business address.
type ArtifactFavorite struct {
	TenantID    uint64 `gorm:"primaryKey;autoIncrement:false"`
	UserID      string `gorm:"primaryKey"`
	SessionID   string `gorm:"primaryKey"`
	MessageID   string `gorm:"primaryKey"`
	Position    int    `gorm:"primaryKey;autoIncrement:false"`
	ContentHash string `gorm:"primaryKey"`
}

// TableName returns the database table name for ArtifactFavorite.
func (ArtifactFavorite) TableName() string { return "octo_artifact_favorites" }
