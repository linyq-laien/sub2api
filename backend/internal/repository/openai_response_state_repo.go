package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type openAIResponseStateRepository struct {
	db *sql.DB
}

// NewOpenAIResponseStateRepository stores Responses conversation turns in
// openai_response_states (migration 253).
func NewOpenAIResponseStateRepository(db *sql.DB) service.OpenAIResponseStateRepository {
	return &openAIResponseStateRepository{db: db}
}

func (r *openAIResponseStateRepository) Save(ctx context.Context, record *service.OpenAIResponseStateRecord) error {
	input, output := record.InputItems, record.OutputItems
	if len(input) == 0 {
		input = json.RawMessage("[]")
	}
	if len(output) == 0 {
		output = json.RawMessage("[]")
	}
	var parent sql.NullString
	if record.ParentResponseID != "" {
		parent = sql.NullString{String: record.ParentResponseID, Valid: true}
	}
	// An untyped nil stores SQL NULL: the turn continues but is not retrievable.
	var object any
	if len(record.ResponseObject) > 0 {
		object = []byte(record.ResponseObject)
	}
	_, err := r.db.ExecContext(ctx, `
INSERT INTO openai_response_states (
    group_id, response_id, user_id, api_key_id, parent_response_id, model,
    input_items, output_items, created_at, expires_at, response_object
) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9, $10, $11::jsonb)
ON CONFLICT (group_id, response_id) DO UPDATE SET
    user_id = EXCLUDED.user_id,
    api_key_id = EXCLUDED.api_key_id,
    parent_response_id = EXCLUDED.parent_response_id,
    model = EXCLUDED.model,
    input_items = EXCLUDED.input_items,
    output_items = EXCLUDED.output_items,
    created_at = EXCLUDED.created_at,
    expires_at = EXCLUDED.expires_at,
    response_object = EXCLUDED.response_object`,
		record.GroupID, record.ResponseID, record.UserID, record.APIKeyID, parent, record.Model,
		[]byte(input), []byte(output), record.CreatedAt, record.ExpiresAt, object,
	)
	return err
}

// GetResponseObject filters on ownership and expiry in SQL, so a foreign or
// expired turn never leaves the database.
func (r *openAIResponseStateRepository) GetResponseObject(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (json.RawMessage, error) {
	var object []byte
	err := r.db.QueryRowContext(ctx, `
SELECT response_object FROM openai_response_states
WHERE group_id = $1 AND response_id = $2 AND expires_at > NOW() AND response_object IS NOT NULL
  AND (user_id = $3 OR (user_id <= 0 AND api_key_id = $4))`, groupID, responseID, userID, apiKeyID).Scan(&object)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(object), nil
}

// GetChain walks parent links from responseID up to maxDepth turns. A turn
// whose parent is missing or expired ends the walk, leaving the root's
// parent_response_id set so the caller can detect the gap.
func (r *openAIResponseStateRepository) GetChain(ctx context.Context, groupID int64, responseID string, maxDepth int) ([]service.OpenAIResponseStateRecord, error) {
	rows, err := r.db.QueryContext(ctx, `
WITH RECURSIVE chain AS (
    SELECT group_id, response_id, user_id, api_key_id, parent_response_id, model,
           input_items, output_items, created_at, expires_at, 1 AS depth
    FROM openai_response_states
    WHERE group_id = $1 AND response_id = $2 AND expires_at > NOW()
    UNION ALL
    SELECT s.group_id, s.response_id, s.user_id, s.api_key_id, s.parent_response_id, s.model,
           s.input_items, s.output_items, s.created_at, s.expires_at, c.depth + 1
    FROM openai_response_states s
    JOIN chain c ON s.group_id = c.group_id AND s.response_id = c.parent_response_id
    WHERE s.expires_at > NOW() AND c.depth < $3
)
SELECT group_id, response_id, user_id, api_key_id, parent_response_id, model,
       input_items, output_items, created_at, expires_at
FROM chain
ORDER BY depth DESC`, groupID, responseID, maxDepth)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var chain []service.OpenAIResponseStateRecord
	for rows.Next() {
		var (
			record service.OpenAIResponseStateRecord
			parent sql.NullString
			input  []byte
			output []byte
		)
		if err := rows.Scan(
			&record.GroupID, &record.ResponseID, &record.UserID, &record.APIKeyID, &parent, &record.Model,
			&input, &output, &record.CreatedAt, &record.ExpiresAt,
		); err != nil {
			return nil, err
		}
		record.ParentResponseID = parent.String
		record.InputItems = json.RawMessage(input)
		record.OutputItems = json.RawMessage(output)
		chain = append(chain, record)
	}
	return chain, rows.Err()
}

func (r *openAIResponseStateRepository) Delete(ctx context.Context, groupID int64, responseID string, userID, apiKeyID int64) (bool, error) {
	result, err := r.db.ExecContext(ctx, `
DELETE FROM openai_response_states
WHERE group_id = $1 AND response_id = $2 AND expires_at > NOW()
  AND (user_id = $3 OR (user_id <= 0 AND api_key_id = $4))`, groupID, responseID, userID, apiKeyID)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

func (r *openAIResponseStateRepository) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	result, err := r.db.ExecContext(ctx, `
DELETE FROM openai_response_states
WHERE ctid IN (
    SELECT ctid FROM openai_response_states WHERE expires_at <= NOW() LIMIT $1
)`, limit)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
