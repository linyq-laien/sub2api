package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// These tests pin the Go side of the SQL contract (argument mapping, NULL
// parents, row order, delete ownership result) against a mock driver. The SQL
// itself (recursive CTE, ctid batch delete) needs a real Postgres and is only
// exercised by migration 253 + runtime.

func TestOpenAIResponseStateRepository_SaveMapsParentAndDefaults(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()

	mock.ExpectExec(`(?s)INSERT INTO openai_response_states.*ON CONFLICT`).
		WithArgs(int64(3), "resp_root", int64(7), int64(9), nil, "m", []byte("[]"), []byte(`[{"type":"message"}]`), now, now.Add(time.Hour), nil).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`(?s)INSERT INTO openai_response_states.*ON CONFLICT`).
		WithArgs(int64(3), "resp_child", int64(7), int64(9), "resp_root", "m", []byte("[]"), []byte("[]"), now, now.Add(time.Hour), []byte(`{"id":"resp_child"}`)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	repo := NewOpenAIResponseStateRepository(db)
	require.NoError(t, repo.Save(context.Background(), &service.OpenAIResponseStateRecord{
		GroupID: 3, ResponseID: "resp_root", UserID: 7, APIKeyID: 9, Model: "m",
		OutputItems: json.RawMessage(`[{"type":"message"}]`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	require.NoError(t, repo.Save(context.Background(), &service.OpenAIResponseStateRecord{
		GroupID: 3, ResponseID: "resp_child", ParentResponseID: "resp_root", UserID: 7, APIKeyID: 9, Model: "m",
		ResponseObject: json.RawMessage(`{"id":"resp_child"}`), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpenAIResponseStateRepository_GetChainKeepsRootToLeafOrder(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now()
	columns := []string{"group_id", "response_id", "user_id", "api_key_id", "parent_response_id", "model", "input_items", "output_items", "created_at", "expires_at"}
	mock.ExpectQuery(`(?s)WITH RECURSIVE chain.*ORDER BY depth DESC`).
		WithArgs(int64(3), "resp_child", 16).
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow(int64(3), "resp_root", int64(7), int64(9), nil, "m", []byte(`[1]`), []byte(`[2]`), now, now).
			AddRow(int64(3), "resp_child", int64(7), int64(9), "resp_root", "m", []byte(`[3]`), []byte(`[4]`), now, now))

	chain, err := NewOpenAIResponseStateRepository(db).GetChain(context.Background(), 3, "resp_child", 16)

	require.NoError(t, err)
	require.Len(t, chain, 2)
	require.Equal(t, "resp_root", chain[0].ResponseID)
	require.Empty(t, chain[0].ParentResponseID, "a NULL parent marks a complete chain")
	require.Equal(t, "resp_root", chain[1].ParentResponseID)
	require.JSONEq(t, `[3]`, string(chain[1].InputItems))
	require.JSONEq(t, `[4]`, string(chain[1].OutputItems))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpenAIResponseStateRepository_DeleteReportsWhetherOwnedRowExisted(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectExec(`(?s)DELETE FROM openai_response_states.*user_id = \$3`).
		WithArgs(int64(3), "resp_a", int64(7), int64(9)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`(?s)DELETE FROM openai_response_states`).
		WithArgs(int64(3), "resp_b", int64(8), int64(10)).WillReturnResult(sqlmock.NewResult(0, 0))
	repo := NewOpenAIResponseStateRepository(db)

	deleted, err := repo.Delete(context.Background(), 3, "resp_a", 7, 9)
	require.NoError(t, err)
	require.True(t, deleted)
	deleted, err = repo.Delete(context.Background(), 3, "resp_b", 8, 10)
	require.NoError(t, err)
	require.False(t, deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpenAIResponseStateRepository_DeleteExpiredReturnsBatchCount(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectExec(`(?s)DELETE FROM openai_response_states.*expires_at <= NOW\(\).*LIMIT \$1`).
		WithArgs(500).WillReturnResult(sqlmock.NewResult(0, 42))

	deleted, err := NewOpenAIResponseStateRepository(db).DeleteExpired(context.Background(), 500)

	require.NoError(t, err)
	require.EqualValues(t, 42, deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}
