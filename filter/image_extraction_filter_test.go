package filter

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	msqlite "modernc.org/sqlite"
)

// TestRenderImageTextExtractionFilter pins the independent extraction layer's
// search field: it reads one JSON path under payload, never the memo content
// column, and renders on every dialect.
func TestRenderImageTextExtractionFilter(t *testing.T) {
	t.Parallel()

	engine, err := NewEngine(NewSchema())
	require.NoError(t, err)

	cases := []struct {
		dialect DialectName
		want    string
	}{
		{DialectSQLite, "JSON_EXTRACT(`memo`.`payload`, '$.imageTextExtraction.searchText')"},
		{DialectMySQL, "JSON_EXTRACT(`memo`.`payload`, '$.imageTextExtraction.searchText')"},
		{DialectPostgres, "memo.payload->'imageTextExtraction'->>'searchText'"},
	}
	for _, tc := range cases {
		stmt, err := engine.CompileToStatement(context.Background(), `image_text.contains("budget")`, RenderOptions{Dialect: tc.dialect})
		require.NoError(t, err)
		require.Contains(t, stmt.SQL, tc.want, tc.dialect)
		require.Equal(t, []any{"%budget%"}, stmt.Args)
	}
}

func TestImageTextExtractionFilterMatchesPayloadOnly(t *testing.T) {
	// The production driver registers a Unicode-aware memos_unicode_lower; the
	// in-process test database registers an ASCII equivalent, which preserves
	// the assertions below.
	require.NoError(t, msqlite.RegisterScalarFunction("memos_unicode_lower", 1, func(_ *msqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if len(args) == 0 || args[0] == nil {
			return nil, nil
		}
		if value, ok := args[0].(string); ok {
			return strings.ToLower(value), nil
		}
		return args[0], nil
	}))

	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	_, err = db.Exec(`CREATE TABLE memo (id INTEGER PRIMARY KEY, content TEXT, payload TEXT)`)
	require.NoError(t, err)
	fixtures := []struct {
		id      int
		content string
		payload string
	}{
		// The keyword appears only in the extraction layer.
		{1, "plain notes", `{"imageTextExtraction":{"searchText":"review budget Q3"}}`},
		// The keyword appears only in the memo content: the extraction search must not match.
		{2, "review budget in markdown", `{}`},
		// No extraction layer at all.
		{3, "unrelated", `{"property":{"hasLink":true}}`},
		// Several attachments whose joined search text carries the keyword.
		{4, "board", `{"imageTextExtraction":{"searchText":"ship it\nreview budget","attachments":[{"searchText":"review budget"}]}}`},
	}
	for _, fixture := range fixtures {
		_, err = db.Exec(`INSERT INTO memo (id, content, payload) VALUES (?, ?, ?)`, fixture.id, fixture.content, fixture.payload)
		require.NoError(t, err)
	}

	engine, err := NewEngine(NewSchema())
	require.NoError(t, err)

	stmt, err := engine.CompileToStatement(context.Background(), `image_text.contains("budget")`, RenderOptions{Dialect: DialectSQLite})
	require.NoError(t, err)
	require.Equal(t, []int{1, 4}, selectMemoIDs(t, db, stmt))

	// Equality uses the same JSON path and never falls back to the content column.
	stmt, err = engine.CompileToStatement(context.Background(), `image_text == "review budget Q3"`, RenderOptions{Dialect: DialectSQLite})
	require.NoError(t, err)
	require.Equal(t, []int{1}, selectMemoIDs(t, db, stmt))

	// A missing path is NULL and does not match an empty-string comparison.
	stmt, err = engine.CompileToStatement(context.Background(), `image_text == ""`, RenderOptions{Dialect: DialectSQLite})
	require.NoError(t, err)
	require.Empty(t, selectMemoIDs(t, db, stmt))
}
