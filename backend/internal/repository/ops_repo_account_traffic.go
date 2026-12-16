package repository

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Attribute attempts to their actual account, even after cross-platform routing.
// Only resolve model names on drilldown. Retry events lack an upstream model
// of their own, so both sides use the client-visible request model.
const opsAccountTrafficSQL = `
WITH selected AS (
  SELECT unnest($3::bigint[]) AS id
), successes AS (
  SELECT account_id,
    CASE WHEN $5::boolean THEN COALESCE(NULLIF(TRIM(requested_model), ''), TRIM(model), '') ELSE '' END AS model_key,
    COUNT(*) AS n, MAX(created_at) AS last_success,
    ROUND(AVG(duration_ms) FILTER (WHERE duration_ms >= 0))::bigint AS avg_ms,
    ROUND(AVG(first_token_ms) FILTER (WHERE first_token_ms >= 0))::bigint AS avg_ttft
  FROM usage_logs
  WHERE created_at >= $1 AND created_at < $2
    AND account_id = ANY($3) AND ($4::bigint IS NULL OR group_id = $4)
  GROUP BY account_id, model_key
), outcomes AS (
  SELECT a.id AS account_id, e.id, e.created_at, x.code, x.upstream, e.is_business_limited,
         CASE WHEN $5 THEN COALESCE(NULLIF(TRIM(e.requested_model), ''), TRIM(e.model), '') ELSE '' END AS model_key,
         COALESCE(NULLIF(e.request_id, ''), 'log:' || e.id::text) AS request_key
  FROM ops_error_logs e
  CROSS JOIN LATERAL (
    -- A recovered HTTP 200 is already counted by usage_logs, never here.
    SELECT e.account_id::text AS account_ref, e.status_code AS code, false AS upstream
    WHERE e.status_code >= 400
    UNION ALL
    -- The flat upstream status mirrors the last event. Use it only for
    -- legacy rows with no event chain; never charge a retry to the winner.
    SELECT e.account_id::text, e.upstream_status_code, true
    WHERE e.upstream_status_code IN (502,503)
      AND CASE WHEN jsonb_typeof(e.upstream_errors) = 'array'
               THEN jsonb_array_length(e.upstream_errors) = 0 ELSE true END
    UNION ALL
    SELECT ev->>'account_id', (ev->>'upstream_status_code')::int, true
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(e.upstream_errors) = 'array'
                                  THEN e.upstream_errors ELSE '[]'::jsonb END) AS ev
    WHERE ev->>'upstream_status_code' IN ('502','503')
  ) x
  JOIN selected a ON a.id::text = x.account_ref
  WHERE e.created_at >= $1 AND e.created_at < $2 AND NOT e.is_count_tokens
    AND ($4::bigint IS NULL OR e.group_id = $4)
), errors AS (
  SELECT account_id, model_key,
    COUNT(*) FILTER (WHERE NOT upstream) AS failed,
    COUNT(*) FILTER (WHERE NOT upstream AND NOT is_business_limited) AS sla_failed,
    MAX(created_at) FILTER (WHERE NOT upstream) AS last_failure,
    (array_agg(id ORDER BY created_at DESC, id DESC) FILTER (WHERE NOT upstream))[1] AS last_failure_id,
    COUNT(*) FILTER (WHERE NOT upstream AND code = 502) AS final_502,
    COUNT(*) FILTER (WHERE NOT upstream AND code = 503) AS final_503,
    COUNT(*) FILTER (WHERE upstream AND code = 502) AS upstream_502,
    COUNT(*) FILTER (WHERE upstream AND code = 503) AS upstream_503,
    COUNT(DISTINCT request_key) FILTER (WHERE upstream AND code = 502) AS affected_502,
    COUNT(DISTINCT request_key) FILTER (WHERE upstream AND code = 503) AS affected_503,
    MAX(created_at) FILTER (WHERE code = 502) AS last_502_at,
    MAX(created_at) FILTER (WHERE code = 503) AS last_503_at,
    (array_agg(id ORDER BY created_at DESC, id DESC) FILTER (WHERE code = 502))[1] AS last_502_id,
    (array_agg(id ORDER BY created_at DESC, id DESC) FILTER (WHERE code = 503))[1] AS last_503_id
  FROM outcomes GROUP BY account_id, model_key
), buckets AS (
  SELECT id AS account_id, '' AS model_key FROM selected WHERE NOT $5
  UNION ALL
  (SELECT account_id, model_key FROM successes WHERE $5
   UNION SELECT account_id, model_key FROM errors WHERE $5)
)
SELECT a.account_id, a.model_key, COALESCE(s.n, 0), COALESCE(e.failed, 0), COALESCE(e.sla_failed, 0),
       s.avg_ms, s.avg_ttft, s.last_success, e.last_failure, e.last_failure_id,
       COALESCE(e.final_502, 0), COALESCE(e.final_503, 0),
       COALESCE(e.upstream_502, 0), COALESCE(e.upstream_503, 0),
       COALESCE(e.affected_502, 0), COALESCE(e.affected_503, 0),
       e.last_502_at, e.last_503_at, e.last_502_id, e.last_503_id
FROM buckets a
LEFT JOIN successes s USING (account_id, model_key)
LEFT JOIN errors e USING (account_id, model_key)`

func (r *opsRepository) GetAccountTraffic(ctx context.Context, filter *service.OpsDashboardFilter, accountIDs []int64, byModel bool) ([]service.OpsTrafficBucket, error) {
	rows, err := r.db.QueryContext(ctx, opsAccountTrafficSQL, filter.StartTime.UTC(), filter.EndTime.UTC(), pq.Array(accountIDs), filter.GroupID, byModel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]service.OpsTrafficBucket, 0, len(accountIDs))
	for rows.Next() {
		var row service.OpsTrafficBucket
		if err := rows.Scan(&row.AccountID, &row.Model, &row.Success, &row.Failed, &row.SLAFailed,
			&row.AvgDurationMs, &row.AvgTTFTMs, &row.LastSuccessAt, &row.LastFailureAt, &row.LastFailureID,
			&row.Final502, &row.Final503,
			&row.Upstream502, &row.Upstream503, &row.Affected502, &row.Affected503,
			&row.Last502At, &row.Last503At, &row.Last502ID, &row.Last503ID); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
