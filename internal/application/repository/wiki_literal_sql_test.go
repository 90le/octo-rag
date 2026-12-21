package repository

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestWikiSearchLiteralPostgresUsesBoundEscapedPattern(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewWikiPageRepository(db)
	for _, tc := range []struct {
		query   string
		literal bool
	}{
		{"100%_done", true}, {"部署", false}, {`C++`, true}, {`a.b`, true}, {`dir\file`, true}, {`x' OR 1=1 --`, true}, {`stardust|skyvault`, false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			// Exactly four predicates, once per field. The where clause
			// filters on the materialized rank rather than running them again.
			var args []driver.Value
			op := `~\* \$1`
			if tc.literal || tc.query == "部署" {
				op = `ILIKE \$1 ESCAPE \$2`
				for i := 0; i < 4; i++ {
					args = append(args, "%"+escapeLikeKeyword(tc.query)+"%", likeEscapeChar)
				}
			} else {
				for i := 0; i < 4; i++ {
					args = append(args, tc.query)
				}
			}
			args = append(args, "kb-1", types.WikiPageStatusPublished, int64(10))
			expected := mock.ExpectQuery(`WITH ranked AS MATERIALIZED .*title ` + op + `.* WHERE match_rank > 0`).WithArgs(args...)
			expected.WillReturnRows(sqlmock.NewRows([]string{"id"}))
			if tc.literal {
				_, err = repo.SearchLiteral(context.Background(), "kb-1", tc.query, 10)
			} else {
				_, err = repo.Search(context.Background(), "kb-1", tc.query, 10)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWikiSourceRefsPostgresUsesJSONBContainmentAndEscapedLike(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewWikiPageRepository(db)
	ctx := context.Background()

	const kid = `doc_1%a`
	const wantNeedle = `["doc_1%a"]`
	const wantLike = `%"doc\_1\%a|%`

	t.Run("ListBySourceRef", func(t *testing.T) {
		mock.ExpectQuery(
			`SELECT \* FROM "wiki_pages" WHERE knowledge_base_id = \$1 AND `+
				`\(\(source_refs @> \$2::jsonb OR source_refs::text LIKE \$3 ESCAPE \$4\)\)`,
		).WithArgs("kb-1", wantNeedle, wantLike, `\`).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		_, err := repo.ListBySourceRef(ctx, "kb-1", kid)
		if err != nil {
			t.Fatal(err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListSlugsBySourceRef", func(t *testing.T) {
		mock.ExpectQuery(
			`SELECT "slug" FROM "wiki_pages" WHERE knowledge_base_id = \$1 AND `+
				`\(\(source_refs @> \$2::jsonb OR source_refs::text LIKE \$3 ESCAPE \$4\)\)`,
		).WithArgs("kb-1", wantNeedle, wantLike, `\`).
			WillReturnRows(sqlmock.NewRows([]string{"slug"}))
		_, err := repo.ListSlugsBySourceRef(ctx, "kb-1", kid)
		if err != nil {
			t.Fatal(err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ListSummariesByKnowledgeIDs", func(t *testing.T) {
		mock.ExpectQuery(
			`SELECT "content","source_refs" FROM "wiki_pages" WHERE `+
				`\(knowledge_base_id = \$1 AND page_type = \$2 AND status <> \$3\) AND `+
				`\(\(source_refs @> \$4::jsonb OR source_refs::text LIKE \$5 ESCAPE \$6 OR `+
				`source_refs @> \$7::jsonb OR source_refs::text LIKE \$8 ESCAPE \$9\)\)`,
		).WithArgs(
			"kb-1", "summary", "archived",
			wantNeedle, wantLike, `\`,
			`["doc-2"]`, `%"doc-2|%`, `\`,
		).WillReturnRows(sqlmock.NewRows([]string{"content", "source_refs"}))
		_, err := repo.ListSummariesByKnowledgeIDs(ctx, "kb-1", []string{kid, "doc-2", kid})
		if err != nil {
			t.Fatal(err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestList_PostgresChineseKeywordUsesSubstringMatch protects Chinese content
// search. The previous predicate used to_tsvector('simple', ...), which keeps
// a whole run of CJK characters as one lexeme, so "数据安全" never matched a
// page whose content contains "数据安全管理系统设计文档". Substring matching
// must be applied to title, content and aliases instead.
func TestList_PostgresChineseKeywordUsesSubstringMatch(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sqlDB.Close() }()
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewWikiPageRepository(db)

	const query = "数据安全"
	const pattern = "%数据安全%"
	const escape = `\`
	where := `knowledge_base_id = \$1 AND \(\(LOWER\(title\) LIKE LOWER\(\$2\) ESCAPE \$3 OR ` +
		`LOWER\(content\) LIKE LOWER\(\$4\) ESCAPE \$5 OR ` +
		`LOWER\(CAST\(aliases AS TEXT\)\) LIKE LOWER\(\$6\) ESCAPE \$7\)\) ` +
		`AND "wiki_pages"\."deleted_at" IS NULL`

	mock.ExpectQuery(`SELECT count\(\*\) FROM "wiki_pages" WHERE `+where).
		WithArgs("kb-1", pattern, escape, pattern, escape, pattern, escape).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(`SELECT \* FROM "wiki_pages" WHERE `+where+` ORDER BY .* LIMIT .*`).
		WithArgs("kb-1", pattern, escape, pattern, escape, pattern, escape, 20).
		WillReturnRows(sqlmock.NewRows([]string{"id", "title"}).
			AddRow("p1", "数据安全管理系统设计文档"))

	pages, total, err := repo.List(context.Background(), &types.WikiPageListRequest{
		KnowledgeBaseID: "kb-1",
		Query:           query,
		Page:            1,
		PageSize:        20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(pages) != 1 || pages[0].ID != "p1" {
		t.Fatalf("unexpected result: total=%d pages=%+v", total, pages)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPublishedWikiReadsFilterBeforePaging(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo := NewWikiPageRepository(db)
	ctx := WithPublishedWikiRead(context.Background())
	rev := `FROM "wiki_page_revisions".*status = \$3 AND \(EXISTS .*p.status = \$6 AND p.deleted_at IS NULL`
	args := []driver.Value{"kb", "page", types.WikiPageStatusPublished, "page", "kb", types.WikiPageStatusPublished}
	mock.ExpectQuery(`SELECT count\(\*\) ` + rev).WithArgs(args...).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(rev + `.*ORDER BY version DESC LIMIT`).WithArgs(append(args, 1)...).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("revision"))
	if rows, total, err := repo.ListRevisions(ctx, "kb", "page", 1, 0); err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("revision list: %v rows=%d total=%d", err, len(rows), total)
	}
	mock.ExpectQuery(rev + `.*version = \$7`).WithArgs(append(args, 2, 1)...).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := repo.GetRevision(ctx, "kb", "page", 2); err != ErrWikiPageNotFound {
		t.Fatalf("revision: %v", err)
	}
	mock.ExpectQuery(`SELECT count\(\*\) FROM "wiki_pages".*status = \$4`).WithArgs("kb", "entity", "archived", "published").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	if _, total, err := repo.ListByTypeLight(ctx, "kb", "entity", 1, 0); err != nil || total != 0 {
		t.Fatalf("index: %v", err)
	}
	mock.ExpectQuery(`FROM "wiki_pages".*status = \$3.*ORDER BY`).WithArgs("kb", "archived", "published").WillReturnRows(sqlmock.NewRows([]string{"slug"}))
	if _, err := repo.ListAll(ctx, "kb"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
