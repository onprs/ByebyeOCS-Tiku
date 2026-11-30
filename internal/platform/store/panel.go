package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type PanelPage struct {
	Items      []json.RawMessage `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}

type PanelFilter struct {
	Cursor string
	Model  string
	Status string
	Limit  int
}

func PanelCursor(value string) (time.Time, string, error) {
	if value == "" {
		return time.Now().Add(time.Minute), "~", nil
	}
	if len(value) > 512 {
		return time.Time{}, "", errors.New("分页游标无效")
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	parts := strings.SplitN(string(data), "|", 2)
	if err != nil || len(parts) != 2 || len(parts[1]) < 1 || len(parts[1]) > 128 {
		return time.Time{}, "", errors.New("分页游标无效")
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", errors.New("分页游标无效")
	}
	return at, parts[1], nil
}

func (s *Store) panelPage(ctx context.Context, statement string, args []any, limit int) (PanelPage, error) {
	page := PanelPage{Items: make([]json.RawMessage, 0, limit)}
	rows, err := s.pool.Query(ctx, statement, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var lastAt time.Time
	var lastID string
	for rows.Next() {
		var data json.RawMessage
		var at time.Time
		var id string
		if err := rows.Scan(&data, &at, &id); err != nil {
			return page, err
		}
		if len(page.Items) == limit {
			cursor := base64.RawURLEncoding.EncodeToString([]byte(lastAt.UTC().Format(time.RFC3339Nano) + "|" + lastID))
			page.NextCursor = &cursor
			break
		}
		page.Items = append(page.Items, data)
		lastAt, lastID = at, id
	}
	return page, rows.Err()
}

func panelWhere(filter PanelFilter, modelColumn, statusColumn string) (string, []any, error) {
	at, id, err := PanelCursor(filter.Cursor)
	if err != nil {
		return "", nil, err
	}
	args := []any{at, id}
	where := "(created_at, id) < ($1, $2)"
	if filter.Model != "" {
		args = append(args, filter.Model)
		where += fmt.Sprintf(" AND %s=$%d", modelColumn, len(args))
	}
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(" AND %s=$%d", statusColumn, len(args))
	}
	args = append(args, filter.Limit+1)
	return where, args, nil
}

const panelFacts = `WITH facts AS (
 SELECT q.request_id AS id,q.offering_id AS model_id,q.mode,q.cache_scope,q.status,q.cache_hit,q.usage,q.latency_ms,
        COALESCE(r.error_code,'') AS error_code,COALESCE(r.created_at,q.created_at) AS created_at
 FROM tiku.queries q LEFT JOIN tiku.requests r USING(request_id)
 UNION ALL
 SELECT r.request_id,'','','',r.state,false,'{}'::jsonb,0,COALESCE(r.error_code,''),r.created_at
 FROM tiku.requests r WHERE NOT EXISTS (SELECT 1 FROM tiku.queries q WHERE q.request_id=r.request_id)
) `

func (s *Store) PanelRequests(ctx context.Context, filter PanelFilter) (PanelPage, error) {
	requestWhere, args, err := panelWhere(filter, "q.offering_id", "COALESCE(q.status,r.state)")
	if err != nil {
		return PanelPage{}, err
	}
	queryWhere, _, err := panelWhere(filter, "q.offering_id", "q.status")
	if err != nil {
		return PanelPage{}, err
	}
	requestWhere = strings.Replace(requestWhere, "(created_at, id)", "(r.created_at, r.request_id)", 1)
	queryWhere = strings.Replace(queryWhere, "(created_at, id)", "(q.created_at, q.request_id)", 1)
	limit := fmt.Sprintf("$%d", len(args))
	// 两个来源分别按索引取有限页，再合并；兼容 v1 没有幂等记录的查询。
	statement := `WITH facts AS (
 (SELECT r.request_id AS id,COALESCE(q.offering_id,'') AS model_id,COALESCE(q.mode,'') AS mode,
  COALESCE(q.cache_scope,'') AS cache_scope,COALESCE(q.status,r.state) AS status,COALESCE(q.cache_hit,false) AS cache_hit,
  COALESCE(q.usage,'{}'::jsonb) AS usage,COALESCE(q.latency_ms,0) AS latency_ms,COALESCE(r.error_code,'') AS error_code,r.created_at
  FROM tiku.requests r LEFT JOIN tiku.queries q ON q.request_id=r.request_id WHERE ` + requestWhere + `
  ORDER BY r.created_at DESC,r.request_id DESC LIMIT ` + limit + `)
 UNION ALL
 (SELECT q.request_id AS id,q.offering_id AS model_id,q.mode,q.cache_scope,q.status,q.cache_hit,q.usage,q.latency_ms,
  '' AS error_code,q.created_at FROM tiku.queries q
  WHERE NOT EXISTS (SELECT 1 FROM tiku.requests r WHERE r.request_id=q.request_id) AND ` + queryWhere + `
  ORDER BY q.created_at DESC,q.request_id DESC LIMIT ` + limit + `))
 SELECT to_jsonb(facts),created_at,id FROM facts ORDER BY created_at DESC,id DESC LIMIT ` + limit
	return s.panelPage(ctx, statement, args, filter.Limit)
}

func (s *Store) PanelRequest(ctx context.Context, id string) (json.RawMessage, error) {
	var data json.RawMessage
	err := s.pool.QueryRow(ctx, panelFacts+`SELECT to_jsonb(facts) || jsonb_build_object(
 'answer',(SELECT answer FROM tiku.queries WHERE request_id=$1),
 'cache_entry_id',(SELECT cache_entry_id FROM tiku.queries WHERE request_id=$1),
 'calls',COALESCE((SELECT jsonb_agg(jsonb_build_object('slot',slot,'model_id',model_id,'status',status,
 'input_tokens',input_tokens,'output_tokens',output_tokens,'total_tokens',total_tokens,'usage_complete',usage_complete,
 'latency_ms',latency_ms,'error_code',error_code) ORDER BY created_at,id) FROM tiku.model_calls WHERE request_id=$1),'[]'::jsonb)
 ) FROM facts WHERE id=$1`, id).Scan(&data)
	return data, err
}

func panelUUIDWhere(filter PanelFilter, modelColumn, statusColumn string) (string, []any, error) {
	where, args, err := panelWhere(filter, modelColumn, statusColumn)
	if err != nil {
		return "", nil, err
	}
	if filter.Cursor == "" {
		args[1] = "ffffffff-ffff-ffff-ffff-ffffffffffff"
	}
	return strings.Replace(where, "(created_at, id) < ($1, $2)", "(created_at, sort_id) < ($1, $2::uuid)", 1), args, nil
}

const panelCacheFacts = `WITH facts AS (SELECT id AS sort_id,id::text,offering_id AS model_id,scope,question_title,question_type,
 answer,source_request_id,created_at,expires_at,invalidated_at,invalidation_reason,invalidated_by,
 CASE WHEN invalidated_at IS NOT NULL THEN 'invalidated' WHEN expires_at<=now() THEN 'expired' ELSE 'active' END AS status
 FROM tiku.cache_entries) `

func (s *Store) PanelCache(ctx context.Context, filter PanelFilter) (PanelPage, error) {
	where, args, err := panelUUIDWhere(filter, "model_id", "status")
	if err != nil {
		return PanelPage{}, err
	}
	statement := panelCacheFacts + `SELECT to_jsonb(facts)-'sort_id',created_at,id FROM facts WHERE ` + where + fmt.Sprintf(` ORDER BY created_at DESC,sort_id DESC LIMIT $%d`, len(args))
	return s.panelPage(ctx, statement, args, filter.Limit)
}

func (s *Store) PanelOverview(ctx context.Context) (json.RawMessage, error) {
	var data json.RawMessage
	err := s.pool.QueryRow(ctx, `WITH recent AS (
 SELECT count(*) AS queries,
        count(*) FILTER(WHERE cache_hit) AS cache_hits,
        count(*) FILTER(WHERE usage->>'complete' IS DISTINCT FROM 'true') AS incomplete,
        COALESCE(sum(CASE WHEN usage->>'input_tokens' ~ '^[0-9]+$' THEN (usage->>'input_tokens')::bigint END),0) AS input_tokens,
        COALESCE(sum(CASE WHEN usage->>'output_tokens' ~ '^[0-9]+$' THEN (usage->>'output_tokens')::bigint END),0) AS output_tokens
 FROM tiku.queries WHERE created_at>=now()-interval '24 hours'
), daily AS (
 SELECT to_char(d.day,'YYYY-MM-DD') AS date,
        count(q.request_id) AS queries,
        count(q.request_id) FILTER(WHERE q.cache_hit) AS cache_hits,
        count(q.request_id) FILTER(WHERE q.usage->>'complete' IS DISTINCT FROM 'true') AS incomplete
 FROM generate_series(date_trunc('day', now()) - interval '13 days', date_trunc('day', now()), interval '1 day') AS d(day)
 LEFT JOIN tiku.queries q ON q.created_at >= d.day AND q.created_at < d.day + interval '1 day'
 GROUP BY d.day
 ORDER BY d.day
), by_model AS (
 SELECT q.offering_id AS model_id,
        COALESCE(max(o.display_name), q.offering_id) AS display_name,
        count(*) AS queries,
        count(*) FILTER(WHERE q.cache_hit) AS cache_hits,
        count(*) FILTER(WHERE q.usage->>'complete' IS DISTINCT FROM 'true') AS incomplete,
        COALESCE(sum(CASE WHEN q.usage->>'input_tokens' ~ '^[0-9]+$' THEN (q.usage->>'input_tokens')::bigint END),0) AS input_tokens,
        COALESCE(sum(CASE WHEN q.usage->>'output_tokens' ~ '^[0-9]+$' THEN (q.usage->>'output_tokens')::bigint END),0) AS output_tokens
 FROM tiku.queries q
 LEFT JOIN tiku.offerings o ON o.public_id = q.offering_id
 GROUP BY q.offering_id
), total AS (
 SELECT COALESCE(sum(queries),0) AS queries,COALESCE(sum(cache_hits),0) AS cache_hits,
        COALESCE(sum(incomplete),0) AS incomplete,COALESCE(sum(input_tokens),0) AS input_tokens,
        COALESCE(sum(output_tokens),0) AS output_tokens
 FROM by_model
), coverage AS (
 SELECT count(*) AS published,
        count(*) FILTER(WHERE pricing IS NOT NULL AND pricing->>'input_micros_per_million_tokens' IS NOT NULL) AS priced
 FROM tiku.offerings WHERE enabled
)
SELECT jsonb_build_object(
 'queries',(SELECT queries FROM recent),
 'cache_hits',(SELECT cache_hits FROM recent),
 'incomplete',(SELECT incomplete FROM recent),
 'input_tokens',(SELECT input_tokens FROM recent),
 'output_tokens',(SELECT output_tokens FROM recent),
 'all_time',(SELECT jsonb_build_object('queries',queries,'cache_hits',cache_hits,'incomplete',incomplete,
   'input_tokens',input_tokens,'output_tokens',output_tokens) FROM total),
 'daily',COALESCE((SELECT jsonb_agg(jsonb_build_object('date',date,'queries',queries,'cache_hits',cache_hits,'incomplete',incomplete)
   ORDER BY date) FROM daily),'[]'::jsonb),
 'by_model',COALESCE((SELECT jsonb_agg(jsonb_build_object('model_id',model_id,'display_name',display_name,
   'queries',queries,'cache_hits',cache_hits,'input_tokens',input_tokens,'output_tokens',output_tokens)
   ORDER BY queries DESC,model_id) FROM by_model),'[]'::jsonb),
 'pricing',(SELECT jsonb_build_object('published',published,'priced',priced) FROM coverage),
 'pending',(SELECT count(*) FROM tiku.requests WHERE state='pending' AND created_at>=now()-interval '24 hours'),
 'failed',(SELECT count(*) FROM tiku.requests WHERE state IN ('failed','unknown') AND created_at>=now()-interval '24 hours'),
 'active_cache',(SELECT count(*) FROM tiku.cache_entries WHERE invalidated_at IS NULL AND expires_at>now()))`).Scan(&data)
	return data, err
}

func (s *Store) PanelAudit(ctx context.Context, filter PanelFilter) (PanelPage, error) {
	where, args, err := panelUUIDWhere(filter, "resource_id", "action")
	if err != nil {
		return PanelPage{}, err
	}
	statement := `WITH facts AS (SELECT id AS sort_id,id::text,actor,action,resource_id,detail,created_at FROM tiku.panel_audit)
 SELECT to_jsonb(facts)-'sort_id',created_at,id FROM facts WHERE ` + where + fmt.Sprintf(` ORDER BY created_at DESC,sort_id DESC LIMIT $%d`, len(args))
	return s.panelPage(ctx, statement, args, filter.Limit)
}

func (s *Store) PanelModelTests(ctx context.Context) (map[string]json.RawMessage, error) {
	result := make(map[string]json.RawMessage)
	rows, err := s.pool.Query(ctx, `SELECT model_id,jsonb_build_object('kind',kind,'status',status,'error_code',error_code,'created_at',created_at,'latency_ms',latency_ms)
 FROM (SELECT DISTINCT ON(model_id) * FROM tiku.model_tests ORDER BY model_id,created_at DESC,id DESC) latest`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var data json.RawMessage
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		result[id] = data
	}
	return result, rows.Err()
}

func recordPanelAudit(ctx context.Context, tx pgx.Tx, actor, action, resourceID string, detail any) error {
	data, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO tiku.panel_audit(id,actor,action,resource_id,detail) VALUES($1,$2,$3,$4,$5)`, NewUUID(), actor, action, resourceID, string(data))
	return err
}

func (s *Store) PanelRecordAudit(ctx context.Context, actor, action, resourceID string, detail any) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollback(tx)
	if err := recordPanelAudit(ctx, tx, actor, action, resourceID, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) PanelSetModel(ctx context.Context, actor, modelID string, enabled bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollback(tx)
	if _, err := tx.Exec(ctx, `INSERT INTO tiku.model_overrides(model_id,disabled) VALUES($1,$2)
 ON CONFLICT(model_id) DO UPDATE SET disabled=excluded.disabled,updated_at=now()`, modelID, !enabled); err != nil {
		return err
	}
	if err := recordPanelAudit(ctx, tx, actor, "model.state", modelID, map[string]any{"enabled": enabled}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) PanelInvalidate(ctx context.Context, actor, entryID, reason string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollback(tx)
	var id, scope, scopeKeyHash string
	var audioDigests []string
	if err := tx.QueryRow(ctx, `SELECT id::text, scope, scope_key_hash, audio_digests FROM tiku.cache_entries WHERE id=$1 FOR UPDATE`, entryID).
		Scan(&id, &scope, &scopeKeyHash, &audioDigests); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE tiku.cache_entries SET invalidated_at=now(),invalidation_reason=$2,invalidated_by=$3
 WHERE id=$1 AND invalidated_at IS NULL AND expires_at>now()`, entryID, reason, "panel:"+actor)
	if err != nil {
		return false, err
	}
	invalidated := tag.RowsAffected() == 1
	if invalidated && len(audioDigests) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE tiku.audio_transcriptions
 SET invalidated_at=now(),invalidation_reason=$4,invalidated_by=$5
 WHERE invalidated_at IS NULL AND scope=$1 AND scope_key_hash=$2 AND audio_digest=ANY($3)`,
			scope, scopeKeyHash, audioDigests, reason, "panel:"+actor); err != nil {
			return false, err
		}
	}
	if err := recordPanelAudit(ctx, tx, actor, "cache.invalidate", id, map[string]any{"reason": reason, "invalidated": invalidated}); err != nil {
		return false, err
	}
	return invalidated, tx.Commit(ctx)
}
