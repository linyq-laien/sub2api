package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type openAIFileRepository struct {
	db *sql.DB
}

// NewOpenAIFileRepository 创建 Files API 仓储（原生 database/sql，文件内容存 BYTEA）。
func NewOpenAIFileRepository(db *sql.DB) service.OpenAIFileRepository {
	return &openAIFileRepository{db: db}
}

// 未过期条件；过期文件对读取与列表不可见，物理删除交给清理任务。
const openAIFileLiveSQL = "(expires_at IS NULL OR expires_at > NOW())"

const openAIFileMetaColumns = "id, user_id, api_key_id, group_id, filename, purpose, bytes, content_type, created_at, expires_at"

func (r *openAIFileRepository) CreateOpenAIFile(ctx context.Context, file *service.OpenAIFile) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO openai_files (id, user_id, api_key_id, group_id, filename, purpose, bytes, content_type, data, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		file.ID, file.UserID, file.APIKeyID, file.GroupID, file.Filename, file.Purpose,
		file.Bytes, file.ContentType, file.Data, file.CreatedAt, file.ExpiresAt)
	return err
}

type openAIFileRowScanner interface {
	Scan(dest ...any) error
}

func scanOpenAIFile(row openAIFileRowScanner, withData bool) (*service.OpenAIFile, error) {
	var (
		f       service.OpenAIFile
		groupID sql.NullInt64
		expires sql.NullTime
	)
	dest := []any{&f.ID, &f.UserID, &f.APIKeyID, &groupID, &f.Filename, &f.Purpose, &f.Bytes, &f.ContentType, &f.CreatedAt, &expires}
	if withData {
		dest = append(dest, &f.Data)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if groupID.Valid {
		v := groupID.Int64
		f.GroupID = &v
	}
	if expires.Valid {
		v := expires.Time
		f.ExpiresAt = &v
	}
	return &f, nil
}

func (r *openAIFileRepository) GetOpenAIFile(ctx context.Context, userID int64, id string, withData bool) (*service.OpenAIFile, error) {
	columns := openAIFileMetaColumns
	if withData {
		columns += ", data"
	}
	file, err := scanOpenAIFile(r.db.QueryRowContext(ctx,
		"SELECT "+columns+" FROM openai_files WHERE id = $1 AND user_id = $2 AND "+openAIFileLiveSQL, id, userID), withData)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrOpenAIFileNotFound
	}
	return file, err
}

func (r *openAIFileRepository) ListOpenAIFiles(ctx context.Context, userID int64, filter service.OpenAIFileListFilter) ([]*service.OpenAIFile, bool, error) {
	query := "SELECT " + openAIFileMetaColumns + " FROM openai_files WHERE user_id = $1 AND " + openAIFileLiveSQL
	args := []any{userID}
	if filter.Purpose != "" {
		args = append(args, filter.Purpose)
		query += " AND purpose = $" + itoa(len(args))
	}
	asc := filter.Order == service.OpenAIFileListOrderAsc
	if filter.After != "" {
		args = append(args, filter.After, userID)
		cmp := "<"
		if asc {
			cmp = ">"
		}
		// 游标不存在（或不属于该用户）时子查询为 NULL，比较结果为空集。
		query += " AND seq " + cmp + " (SELECT seq FROM openai_files WHERE id = $" + itoa(len(args)-1) + " AND user_id = $" + itoa(len(args)) + ")"
	}
	if asc {
		query += " ORDER BY seq ASC"
	} else {
		query += " ORDER BY seq DESC"
	}
	// 多取一行判断 has_more。
	args = append(args, filter.Limit+1)
	query += " LIMIT $" + itoa(len(args))

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	var files []*service.OpenAIFile
	for rows.Next() {
		file, err := scanOpenAIFile(rows, false)
		if err != nil {
			return nil, false, err
		}
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(files) > filter.Limit
	if hasMore {
		files = files[:filter.Limit]
	}
	return files, hasMore, nil
}

func (r *openAIFileRepository) DeleteOpenAIFile(ctx context.Context, userID int64, id string) (bool, error) {
	res, err := r.db.ExecContext(ctx, "DELETE FROM openai_files WHERE id = $1 AND user_id = $2 AND "+openAIFileLiveSQL, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *openAIFileRepository) DeleteExpiredOpenAIFiles(ctx context.Context, limit int) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
DELETE FROM openai_files WHERE seq IN (
    SELECT seq FROM openai_files WHERE expires_at IS NOT NULL AND expires_at <= $1 ORDER BY expires_at LIMIT $2
)`, time.Now(), limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
