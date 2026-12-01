package test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// memoListHTTPResponse is the subset of ListMemosResponse exercised here.
type memoListHTTPResponse struct {
	Memos []struct {
		Name       string `json:"name"`
		Content    string `json:"content"`
		Visibility string `json:"visibility"`
		CreateTime string `json:"createTime"`
	} `json:"memos"`
	NextPageToken string `json:"nextPageToken"`
}

func memoListQuery(values url.Values) string {
	return "/api/memos?" + values.Encode()
}

func signInUser(t *testing.T, inst *instance, username, password string) string {
	t.Helper()
	status, body := inst.do(t, http.MethodPost, "/api/auth/signin", "", map[string]any{
		"passwordCredentials": map[string]any{
			"username": username,
			"password": password,
		},
	})
	require.Equal(t, http.StatusOK, status, "sign-in for %s should succeed: %s", username, body)
	var signedIn struct {
		AccessToken string `json:"accessToken"`
	}
	require.NoError(t, json.Unmarshal(body, &signedIn))
	require.NotEmpty(t, signedIn.AccessToken)
	return signedIn.AccessToken
}

// TestMemoCursorPaginationOverHTTPGateway exercises the stable cursor through
// the real gRPC-Gateway HTTP route (GET /api/memos), so token encoding in the
// query string, the 400 mapping for rejected tokens, and cross-user rejection
// over real bearer auth are all covered end to end on SQLite.
func TestMemoCursorPaginationOverHTTPGateway(t *testing.T) {
	ctx := context.Background()
	inst := bootInstance(ctx, t, instanceOptions{})

	inst.createAdmin(t)
	adminToken := inst.signIn(t)

	// Six memos sharing one second-resolution create time; the unique internal
	// id must break the tie in descending order.
	const fixedCreateTime = "2024-01-02T03:04:05Z"
	createdNames := make([]string, 0, 6)
	for i := range 6 {
		status, body := inst.do(t, http.MethodPost, "/api/memos", adminToken, map[string]any{
			"content":    "http-cursor-same-second-" + string(rune('a'+i)),
			"visibility": "PRIVATE",
			"createTime": fixedCreateTime,
		})
		require.Equal(t, http.StatusOK, status, "creating memo %d should succeed: %s", i, body)
		var created struct {
			Name string `json:"name"`
		}
		require.NoError(t, json.Unmarshal(body, &created))
		createdNames = append(createdNames, created.Name)
	}

	// Walk the default feed with page size 2 over HTTP.
	wantOrder := slices.Clone(createdNames)
	slices.Reverse(wantOrder)

	var walkedNames []string
	var firstCursor string
	pageToken := ""
	for page := 0; ; page++ {
		q := url.Values{}
		q.Set("pageSize", "2")
		if pageToken != "" {
			q.Set("pageToken", pageToken)
		}
		status, body := inst.do(t, http.MethodGet, memoListQuery(q), adminToken, nil)
		require.Equal(t, http.StatusOK, status, "cursor page %d should succeed: %s", page, body)

		var resp memoListHTTPResponse
		require.NoError(t, json.Unmarshal(body, &resp))
		for _, memo := range resp.Memos {
			walkedNames = append(walkedNames, memo.Name)
		}

		if resp.NextPageToken == "" {
			break
		}
		require.True(t, strings.HasPrefix(resp.NextPageToken, "memoc1."),
			"default feed must return the signed cursor format, got %q", resp.NextPageToken[:min(16, len(resp.NextPageToken))])
		if firstCursor == "" {
			firstCursor = resp.NextPageToken
		}
		pageToken = resp.NextPageToken
		require.Less(t, page, 10, "pagination must terminate")
	}
	require.Equal(t, wantOrder, walkedNames, "same-second memos must order by unique id descending")
	require.Len(t, slices.Compact(slices.Clone(walkedNames)), len(walkedNames), "no repeats across pages")
	require.NotEmpty(t, firstCursor)

	// A tampered cursor is rejected at the gateway with InvalidArgument -> 400.
	parts := strings.Split(firstCursor, ".")
	require.Len(t, parts, 3)
	replacement := byte('B')
	if parts[1][0] == 'B' {
		replacement = 'C'
	}
	tampered := parts[0] + "." + string(replacement) + parts[1][1:] + "." + parts[2]
	q := url.Values{}
	q.Set("pageToken", tampered)
	status, body := inst.do(t, http.MethodGet, memoListQuery(q), adminToken, nil)
	require.Equal(t, http.StatusBadRequest, status, "tampered token must be rejected: %s", body)
	require.Contains(t, string(body), `"code":3`)

	// The cursor is bound to the filter: reusing it with a different filter is
	// rejected even though the token itself is authentic.
	q = url.Values{}
	q.Set("pageToken", firstCursor)
	q.Set("filter", `content.contains("no-such-marker")`)
	status, body = inst.do(t, http.MethodGet, memoListQuery(q), adminToken, nil)
	require.Equal(t, http.StatusBadRequest, status, "filter-changing token reuse must be rejected: %s", body)
	require.Contains(t, string(body), "does not match the current filter")

	// A second authenticated user cannot reuse the admin's cursor, and their own
	// feed stays empty because all six admin memos are PRIVATE.
	status, body = inst.do(t, http.MethodPost, "/api/users", adminToken, map[string]any{
		"username": "http-cursor-user2",
		"password": "http-cursor-password2",
		"email":    "http-cursor-user2@example.test",
	})
	require.Equal(t, http.StatusOK, status, "admin should create the second user: %s", body)
	user2Token := signInUser(t, inst, "http-cursor-user2", "http-cursor-password2")

	q = url.Values{}
	q.Set("pageToken", firstCursor)
	status, body = inst.do(t, http.MethodGet, memoListQuery(q), user2Token, nil)
	require.Equal(t, http.StatusBadRequest, status, "cross-user cursor reuse must be rejected: %s", body)
	require.Contains(t, string(body), "access context")

	q = url.Values{}
	q.Set("pageSize", "50")
	status, body = inst.do(t, http.MethodGet, memoListQuery(q), user2Token, nil)
	require.Equal(t, http.StatusOK, status, "user2 feed should load: %s", body)
	var user2Feed memoListHTTPResponse
	require.NoError(t, json.Unmarshal(body, &user2Feed))
	require.Empty(t, user2Feed.Memos, "the second user must not see the admin's private memos")

	// Non-default ordering keeps the legacy offset token generation.
	q = url.Values{}
	q.Set("pageSize", "2")
	q.Set("order_by", "create_time asc")
	status, body = inst.do(t, http.MethodGet, memoListQuery(q), adminToken, nil)
	require.Equal(t, http.StatusOK, status, "ascending list should succeed: %s", body)
	var ascResp memoListHTTPResponse
	require.NoError(t, json.Unmarshal(body, &ascResp))
	require.NotEmpty(t, ascResp.NextPageToken)
	require.False(t, strings.HasPrefix(ascResp.NextPageToken, "memoc1."),
		"non-default ordering must keep the legacy offset token")
	raw, err := base64.StdEncoding.DecodeString(ascResp.NextPageToken)
	require.NoError(t, err)
	require.NotEmpty(t, raw)
	require.Equal(t, byte(0x08), raw[0], "legacy token is the protobuf PageToken wire format")
}
