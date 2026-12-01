package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponseStateRepository_GetResponseObjectIsOwnerAndExpiryScoped(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectQuery(`(?s)SELECT response_object FROM openai_response_states.*expires_at > NOW\(\).*response_object IS NOT NULL.*user_id = \$3 OR \(user_id <= 0 AND api_key_id = \$4\)`).
		WithArgs(int64(3), "resp_a", int64(7), int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"response_object"}).AddRow([]byte(`{"id":"resp_a"}`)))
	mock.ExpectQuery(`(?s)SELECT response_object FROM openai_response_states`).
		WithArgs(int64(3), "resp_a", int64(8), int64(10)).
		WillReturnError(sql.ErrNoRows)
	repo := NewOpenAIResponseStateRepository(db)

	object, err := repo.GetResponseObject(context.Background(), 3, "resp_a", 7, 9)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"resp_a"}`, string(object))

	object, err = repo.GetResponseObject(context.Background(), 3, "resp_a", 8, 10)
	require.NoError(t, err, "a missing, foreign or expired turn is not an error")
	require.Nil(t, object)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpenAIResponseStateRepository_GetResponseObjectPropagatesFailures(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectQuery(`SELECT response_object`).WillReturnError(sql.ErrConnDone)

	object, err := NewOpenAIResponseStateRepository(db).GetResponseObject(context.Background(), 3, "resp_a", 7, 9)

	require.ErrorIs(t, err, sql.ErrConnDone)
	require.Nil(t, object)
}
