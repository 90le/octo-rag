package types

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestWikiSourceDocCurrent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&Knowledge{}))

	base := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	later := base.Add(time.Second)
	page := WikiPage{TenantID: 1, KnowledgeBaseID: "kb", UpdatedAt: base}
	doc := Knowledge{TenantID: 1, KnowledgeBaseID: "kb", Type: "file", EnableStatus: "enabled", UpdatedAt: later}
	require.False(t, WikiSourceDocCurrent(nil, &doc))
	require.False(t, WikiSourceDocCurrent(&page, nil))
	verify := func(p *WikiPage) bool { return WikiSourceDocsCurrent(t.Context(), db, 1, p) }
	require.True(t, verify(&page))
	require.False(t, verify(nil))
	require.False(t, WikiSourceDocsCurrent(t.Context(), nil, 1, &page))
	require.False(t, WikiSourceDocsCurrent(t.Context(), db, 2, &page))
	page.SourceRefs = StringArray{"missing"}
	require.False(t, verify(&page))

	for _, tc := range []struct {
		name   string
		change func(*Knowledge)
		want   bool
	}{
		{"postprocess", nil, true},
		{"disabled", func(d *Knowledge) { d.EnableStatus = "disabled" }, false},
		{"deleted", func(d *Knowledge) { d.DeletedAt = gorm.DeletedAt{Time: base, Valid: true} }, false},
		{"deleting", func(d *Knowledge) { d.ParseStatus = ParseStatusDeleting }, false},
		{"cancelled", func(d *Knowledge) { d.ParseStatus = ParseStatusCancelled }, false},
		{"draft", func(d *Knowledge) {
			d.Type = KnowledgeTypeManual
			require.NoError(t, d.SetManualMetadata(NewManualKnowledgeMetadata("draft", ManualKnowledgeStatusDraft, 1)))
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, p := doc, page
			d.ID = tc.name
			if tc.change != nil {
				tc.change(&d)
			}
			p.SourceRefs = StringArray{d.ID}
			require.Equal(t, tc.want, WikiSourceDocCurrent(&p, &d))
			require.NoError(t, db.Create(&d).Error)
			require.Equal(t, tc.want, verify(&p))
		})
	}
	page.SourceRefs = StringArray{"postprocess", ""}
	require.False(t, verify(&page))
	page.SourceRefs = StringArray{"postprocess"}
	other := page
	other.TenantID = 2
	require.False(t, WikiSourceDocsCurrent(t.Context(), db, 2, &other))
	other = page
	other.KnowledgeBaseID = "other"
	require.False(t, verify(&other))

	for _, tc := range []struct {
		name                         string
		updated, reviewed, published time.Time
		want                         bool
	}{
		{"newer review", base, later, base, false},
		{"newer document", later, base, base, false},
		{"unknown page time", base, later, time.Time{}, false},
		{"equal", later, later, later, true},
		{"rebuilt", later, base, later.Add(time.Second), true},
		{"malformed", base, base, later, false},
		{"withdrawn", base, base, later, false},
		{"expired", base, base, later, false},
		{"fingerprint mismatch", base, base, later, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, p := doc, page
			d.ID, d.UpdatedAt = tc.name, tc.updated
			p.SourceRefs, p.UpdatedAt = StringArray{d.ID}, tc.published
			review := KnowledgeLifecycle{
				Revision: 1, State: "approved", Owner: "owner", Product: "sample", Version: "1", SourceRef: "manual",
				SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: tc.reviewed,
				ValidFrom: base, ValidUntil: base.Add(time.Hour), Fingerprint: KnowledgeFingerprint(&d),
			}
			switch tc.name {
			case "withdrawn":
				review.State = "withdrawn"
			case "expired":
				review.ValidUntil = later
			case "fingerprint mismatch":
				review.Fingerprint = "old"
			}
			raw, err := json.Marshal(review)
			require.NoError(t, err)
			value := string(raw)
			if tc.name == "malformed" {
				value = "{"
			}
			d.OctoLifecycle = &value
			require.Equal(t, tc.want, WikiSourceDocCurrent(&p, &d))
			require.NoError(t, db.Create(&d).Error)
			// OctoLifecycle is read-only on the GORM model.
			require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle = ? WHERE id = ?", value, d.ID).Error)
			require.Equal(t, tc.want, verify(&p))
		})
	}
}

func TestWikiSourceContentUpdatedAt(t *testing.T) {
	at := time.Date(2026, 1, 2, 10, 4, 5, 123456789, time.FixedZone("local", 8*3600))
	stamp := at.UTC().Truncate(time.Microsecond)
	processed := stamp.Add(time.Minute)
	doc := Knowledge{EnableStatus: "enabled", UpdatedAt: processed.Add(time.Second), ProcessedAt: &processed}
	page := &WikiPage{UpdatedAt: stamp.Add(-time.Microsecond)}
	legacy := InspectWikiSourceDoc(&doc)
	require.True(t, legacy.CurrentForPage(page))
	require.NoError(t, doc.SetContentUpdatedAt(at))
	require.Equal(t, "2026-01-02T02:04:05.123456Z", doc.GetMetadata()[KnowledgeContentUpdatedAtKey])
	state := InspectWikiSourceDoc(&doc)
	require.False(t, state.CurrentForPage(nil))
	require.False(t, state.CurrentForPage(&WikiPage{}))
	require.False(t, state.CurrentForPage(page))
	require.True(t, legacy.CurrentForPage(page))
	page.UpdatedAt = stamp
	require.True(t, state.CurrentForPage(page))
	page.UpdatedAt = stamp.Add(time.Microsecond)
	require.True(t, state.CurrentForPage(page))
	doc.Channel = ConnectorTypeGitHub
	require.True(t, WikiSourceDocCurrent(page, &doc))

	manual := Knowledge{Type: KnowledgeTypeManual, Metadata: JSON(`{"_knowledge_transfer":{"task":"move"}}`)}
	require.NoError(t, manual.SetContentUpdatedAt(at))
	require.NoError(t, manual.SetManualMetadata(NewManualKnowledgeMetadata("edited", ManualKnowledgeStatusPublish, 2)))
	value, present, err := manual.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, present)
	require.Equal(t, stamp, value)
	fields, err := manual.Metadata.Map()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"task": "move"}, fields[KnowledgeTransferMetadataKey])
	require.NoError(t, manual.SetManualMetadata(nil))
	value, present, err = manual.ContentUpdatedAt()
	require.NoError(t, err)
	require.True(t, present)
	require.Equal(t, stamp, value)
}

func TestWikiSourceInvalidContentUpdatedAt(t *testing.T) {
	for _, raw := range []string{
		`{`, `{"_octo_content_updated_at":123}`, `{"_octo_content_updated_at":" "}`,
		`{"_octo_content_updated_at":"broken"}`, `{"_octo_content_updated_at":"0001-01-01T00:00:00Z"}`,
	} {
		doc := Knowledge{EnableStatus: "enabled", Metadata: JSON(raw)}
		_, present, err := doc.ContentUpdatedAt()
		require.Error(t, err, raw)
		require.False(t, present)
		require.False(t, InspectWikiSourceDoc(&doc).CurrentForPage(&WikiPage{UpdatedAt: time.Now()}))
	}
}

func TestWikiSourceLegacyManualContentUpdatedAt(t *testing.T) {
	edited := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	old := &WikiPage{UpdatedAt: edited.Add(-time.Microsecond)}
	rebuilt := &WikiPage{UpdatedAt: edited}
	for _, tc := range []struct {
		name     string
		metadata string
		edited   bool
		invalid  bool
	}{
		{"first publish", `{"status":"publish","version":1,"updated_at":"2026-01-02T03:04:05.123456Z"}`, false, false},
		{"edited", `{"status":"publish","version":2,"updated_at":" 2026-01-02T03:04:05.123456Z "}`, true, false},
		{"missing", `{"status":"publish","version":2}`, false, true},
		{"malformed", `{"status":"publish","version":2,"updated_at":"bad"}`, false, true},
		{"zero", `{"status":"publish","version":2,"updated_at":"0001-01-01T00:00:00Z"}`, false, true},
		{"explicit wins", `{"status":"publish","version":2,"updated_at":"bad","_octo_content_updated_at":"2026-01-02T03:04:05.123456Z"}`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := &Knowledge{Type: KnowledgeTypeManual, EnableStatus: "enabled", Metadata: JSON(tc.metadata), UpdatedAt: edited.Add(time.Hour)}
			at, present, err := doc.ContentUpdatedAt()
			state := InspectWikiSourceDoc(doc)
			if tc.invalid {
				require.Error(t, err)
				require.False(t, state.CurrentForPage(rebuilt))
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.edited, present)
			if present {
				require.Equal(t, edited, at)
			} else {
				require.True(t, at.IsZero())
			}
			require.Equal(t, !tc.edited, state.CurrentForPage(old))
			require.True(t, state.CurrentForPage(rebuilt))
		})
	}
}
