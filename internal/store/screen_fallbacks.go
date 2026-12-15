package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// ScreenFallbackRow is one persisted anonymized screen-fallback shape grouped by shape_hash.
type ScreenFallbackRow struct {
	ShapeHash         string
	Agent             string
	AgentVersion      string
	Rule              string
	FailLine          int
	FailIndex         int
	FailShape         string
	ShapesJSON        string
	Lines             int
	FirstSeenAtMs     int64
	LastSeenAtMs      int64
	HitCount          int64
	UserCount         int
	LastUserID        int64
	LastHostID        int64
	LastHostName      string
	NotifiedMilestone int64
}

// ScreenFallbackDailyCount holds the hit count for one UTC day (YYYY-MM-DD).
type ScreenFallbackDailyCount struct {
	Day   string `json:"day"`
	Count int64  `json:"count"`
}

// ScreenFallbackUpsert describes a coalesced batch of hits for one shape_hash.
type ScreenFallbackUpsert struct {
	ShapeHash     string
	Agent         string
	AgentVersion  string
	Rule          string
	FailLine      int
	FailIndex     int
	FailShape     string
	ShapesJSON    string
	Lines         int
	FirstSeenAtMs int64
	LastSeenAtMs  int64
	DeltaCount    int64
	DailyDeltas   map[string]int64
	Users         map[int64]int64
	LastUserID    int64
	LastHostID    int64
	LastHostName  string
}

// ScreenFallbackUpsertResult reports post-upsert state for notification evaluation.
type ScreenFallbackUpsertResult struct {
	ShapeHash         string
	WasNew            bool
	HitCount          int64
	NotifiedMilestone int64
}

// ScreenFallbackPendingAlert is a retained shape whose hit_count has reached a
// higher milestone than notified_milestone.
type ScreenFallbackPendingAlert struct {
	ShapeHash         string
	Agent             string
	Rule              string
	HitCount          int64
	NotifiedMilestone int64
	LastSeenAtMs      int64
}

// ScreenFallbackCountState holds current hit_count and notified_milestone from SQLite.
type ScreenFallbackCountState struct {
	HitCount          int64
	NotifiedMilestone int64
}

// ScreenFallbackFilter narrows ListScreenFallbacks queries.
type ScreenFallbackFilter struct {
	Agent string
	Rule  string
	Limit int
}

// ScreenFallbackMilestone returns the highest power-of-10 notification milestone
// reached by count (0 for <=0, 1 for 1..9, 10 for 10..99, 100 for 100..999, ...).
func ScreenFallbackMilestone(count int64) int64 {
	if count <= 0 {
		return 0
	}
	m := int64(1)
	for count/10 >= m {
		m *= 10
	}
	return m
}

// RecordScreenFallbacks persists a batch of coalesced fallback shapes, daily
// counts, and distinct user observations in a single SQLite transaction.
// Sample fields (fail_line, fail_index, fail_shape, shapes_json, lines) are
// always updated together as a single snapshot from the most recent report.
func (s *Store) RecordScreenFallbacks(ctx context.Context, items []ScreenFallbackUpsert) ([]ScreenFallbackUpsertResult, error) {
	if len(items) == 0 {
		return nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	results := make([]ScreenFallbackUpsertResult, 0, len(items))
	nowMs := s.now().UnixMilli()

	// Check which referenced user IDs still exist in users inside this transaction
	// so delayed batches never re-associate deleted users or restore their host info,
	// while still counting anonymous hits and never rolling back the batch.
	userIDSet := make(map[int64]struct{})
	for _, item := range items {
		if item.LastUserID > 0 {
			userIDSet[item.LastUserID] = struct{}{}
		}
		for uid := range item.Users {
			if uid > 0 {
				userIDSet[uid] = struct{}{}
			}
		}
	}
	existingUsers := make(map[int64]bool, len(userIDSet))
	if len(userIDSet) > 0 {
		placeholders := make([]string, 0, len(userIDSet))
		uArgs := make([]any, 0, len(userIDSet))
		for uid := range userIDSet {
			placeholders = append(placeholders, "?")
			uArgs = append(uArgs, uid)
		}
		uRows, err := tx.QueryContext(ctx,
			`SELECT id FROM users WHERE id IN (`+strings.Join(placeholders, ",")+`)`,
			uArgs...,
		)
		if err != nil {
			return nil, err
		}
		for uRows.Next() {
			var uid int64
			if err := uRows.Scan(&uid); err != nil {
				uRows.Close()
				return nil, err
			}
			existingUsers[uid] = true
		}
		uRows.Close()
		if err := uRows.Err(); err != nil {
			return nil, err
		}
	}

	for _, item := range items {
		if item.ShapeHash == "" || item.DeltaCount <= 0 {
			continue
		}
		lastUserID := item.LastUserID
		lastHostID := item.LastHostID
		lastHostName := item.LastHostName
		if lastUserID > 0 && !existingUsers[lastUserID] {
			lastUserID = 0
			lastHostID = 0
			lastHostName = ""
		}
		firstMs := item.FirstSeenAtMs
		if firstMs <= 0 {
			firstMs = nowMs
		}
		lastMs := item.LastSeenAtMs
		if lastMs <= 0 {
			lastMs = firstMs
		}
		if lastMs < firstMs {
			lastMs = firstMs
		}
		shapesJSON := item.ShapesJSON
		if shapesJSON == "" {
			shapesJSON = "[]"
		}

		var existingHits, existingMilestone int64
		err := tx.QueryRowContext(ctx,
			`SELECT hit_count, notified_milestone FROM screen_fallbacks WHERE shape_hash = ?`,
			item.ShapeHash,
		).Scan(&existingHits, &existingMilestone)
		wasNew := err == sql.ErrNoRows
		if err != nil && !wasNew {
			return nil, err
		}

		if wasNew {
			_, err = tx.ExecContext(ctx,
				`INSERT INTO screen_fallbacks (
					shape_hash, agent, agent_version, rule, fail_line, fail_index, fail_shape, shapes_json, lines,
					first_seen_at, last_seen_at, hit_count, last_user_id, last_host_id, last_host_name, notified_milestone
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
				item.ShapeHash, item.Agent, item.AgentVersion, item.Rule, item.FailLine, item.FailIndex, item.FailShape, shapesJSON, item.Lines,
				firstMs, lastMs, item.DeltaCount, lastUserID, lastHostID, lastHostName,
			)
			if err != nil {
				return nil, err
			}
			existingHits = item.DeltaCount
			existingMilestone = 0
		} else {
			_, err = tx.ExecContext(ctx,
				`UPDATE screen_fallbacks SET
					agent_version = CASE WHEN ? >= last_seen_at THEN ? ELSE agent_version END,
					fail_line = CASE WHEN ? >= last_seen_at THEN ? ELSE fail_line END,
					fail_index = CASE WHEN ? >= last_seen_at THEN ? ELSE fail_index END,
					fail_shape = CASE WHEN ? >= last_seen_at THEN ? ELSE fail_shape END,
					shapes_json = CASE WHEN ? >= last_seen_at THEN ? ELSE shapes_json END,
					lines = CASE WHEN ? >= last_seen_at THEN ? ELSE lines END,
					first_seen_at = MIN(first_seen_at, ?),
					last_seen_at = MAX(last_seen_at, ?),
					hit_count = hit_count + ?,
					last_user_id = CASE WHEN ? >= last_seen_at THEN ? ELSE last_user_id END,
					last_host_id = CASE WHEN ? >= last_seen_at THEN ? ELSE last_host_id END,
					last_host_name = CASE WHEN ? >= last_seen_at THEN ? ELSE last_host_name END
				 WHERE shape_hash = ?`,
				lastMs, item.AgentVersion,
				lastMs, item.FailLine,
				lastMs, item.FailIndex,
				lastMs, item.FailShape,
				lastMs, shapesJSON,
				lastMs, item.Lines,
				firstMs,
				lastMs,
				item.DeltaCount,
				lastMs, lastUserID,
				lastMs, lastHostID,
				lastMs, lastHostName,
				item.ShapeHash,
			)
			if err != nil {
				return nil, err
			}
			existingHits += item.DeltaCount
		}

		for day, delta := range item.DailyDeltas {
			if day == "" || delta <= 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO screen_fallback_daily (shape_hash, day, hit_count)
				 VALUES (?, ?, ?)
				 ON CONFLICT(shape_hash, day) DO UPDATE SET hit_count = hit_count + excluded.hit_count`,
				item.ShapeHash, day, delta,
			); err != nil {
				return nil, err
			}
		}

		for uid, seenAt := range item.Users {
			if uid <= 0 || !existingUsers[uid] {
				continue
			}
			if seenAt <= 0 {
				seenAt = lastMs
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO screen_fallback_users (shape_hash, user_id, last_seen_at)
				 VALUES (?, ?, ?)
				 ON CONFLICT(shape_hash, user_id) DO UPDATE SET last_seen_at = MAX(last_seen_at, excluded.last_seen_at)`,
				item.ShapeHash, uid, seenAt,
			); err != nil {
				return nil, err
			}
		}

		results = append(results, ScreenFallbackUpsertResult{
			ShapeHash:         item.ShapeHash,
			WasNew:            wasNew,
			HitCount:          existingHits,
			NotifiedMilestone: existingMilestone,
		})
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return results, nil
}

// UpdateScreenFallbackNotifiedMilestones advances notified_milestone monotonically
// for each shape_hash and returns the set of shape hashes whose rows were actually
// updated (RowsAffected > 0).
func (s *Store) UpdateScreenFallbackNotifiedMilestones(ctx context.Context, milestones map[string]int64) (map[string]bool, error) {
	updated := make(map[string]bool, len(milestones))
	if len(milestones) == 0 {
		return updated, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	for hash, m := range milestones {
		if hash == "" || m <= 0 {
			continue
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE screen_fallbacks
			 SET notified_milestone = ?
			 WHERE shape_hash = ? AND notified_milestone < ?`,
			m, hash, m,
		)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			updated[hash] = true
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

// ListPendingScreenFallbackAlerts returns retained shapes whose cumulative hit_count
// has crossed a milestone higher than their persisted notified_milestone.
func (s *Store) ListPendingScreenFallbackAlerts(ctx context.Context, now time.Time, maxAge time.Duration) ([]ScreenFallbackPendingAlert, error) {
	if now.IsZero() {
		now = s.now()
	}
	query := `SELECT shape_hash, agent, rule, hit_count, notified_milestone, last_seen_at
		FROM screen_fallbacks
		WHERE hit_count > notified_milestone`
	var args []any
	if maxAge > 0 {
		cutoff := now.Add(-maxAge).UnixMilli()
		query += ` AND last_seen_at >= ?`
		args = append(args, cutoff)
	}
	query += ` ORDER BY hit_count DESC, shape_hash ASC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ScreenFallbackPendingAlert
	for rows.Next() {
		var r ScreenFallbackPendingAlert
		if err := rows.Scan(&r.ShapeHash, &r.Agent, &r.Rule, &r.HitCount, &r.NotifiedMilestone, &r.LastSeenAtMs); err != nil {
			return nil, err
		}
		if ScreenFallbackMilestone(r.HitCount) > r.NotifiedMilestone {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// GetScreenFallbackCounts loads current hit_count and notified_milestone values
// from SQLite for the requested shape hashes.
func (s *Store) GetScreenFallbackCounts(ctx context.Context, hashes []string) (map[string]ScreenFallbackCountState, error) {
	out := make(map[string]ScreenFallbackCountState, len(hashes))
	if len(hashes) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(hashes))
	args := make([]any, len(hashes))
	for i, h := range hashes {
		placeholders[i] = "?"
		args[i] = h
	}
	query := `SELECT shape_hash, hit_count, notified_milestone
		FROM screen_fallbacks
		WHERE shape_hash IN (` + strings.Join(placeholders, ",") + `)`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var hash string
		var st ScreenFallbackCountState
		if err := rows.Scan(&hash, &st.HitCount, &st.NotifiedMilestone); err != nil {
			return nil, err
		}
		out[hash] = st
	}
	return out, rows.Err()
}

// ListScreenFallbacks returns retained fallback shapes ordered by most recently seen first.
func (s *Store) ListScreenFallbacks(ctx context.Context, filter ScreenFallbackFilter, maxAge time.Duration, now time.Time) ([]ScreenFallbackRow, error) {
	if now.IsZero() {
		now = s.now()
	}
	var where []string
	var args []any
	userCountExpr := `(SELECT COUNT(*) FROM screen_fallback_users u WHERE u.shape_hash = f.shape_hash)`
	if maxAge > 0 {
		cutoff := now.Add(-maxAge).UnixMilli()
		userCountExpr = `(SELECT COUNT(*) FROM screen_fallback_users u WHERE u.shape_hash = f.shape_hash AND u.last_seen_at >= ?)`
		args = append(args, cutoff)
		where = append(where, `f.last_seen_at >= ?`)
		args = append(args, cutoff)
	}
	if a := strings.TrimSpace(filter.Agent); a != "" {
		where = append(where, `f.agent = ?`)
		args = append(args, a)
	}
	if r := strings.TrimSpace(filter.Rule); r != "" {
		where = append(where, `f.rule = ?`)
		args = append(args, r)
	}

	query := `SELECT
		f.shape_hash, f.agent, f.agent_version, f.rule, f.fail_line, f.fail_index, f.fail_shape, f.shapes_json, f.lines,
		f.first_seen_at, f.last_seen_at, f.hit_count,
		` + userCountExpr + ` AS user_count,
		f.last_user_id, f.last_host_id, f.last_host_name, f.notified_milestone
		FROM screen_fallbacks f`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, ` AND `)
	}
	query += ` ORDER BY f.last_seen_at DESC, f.hit_count DESC, f.shape_hash ASC`
	if filter.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, filter.Limit)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScreenFallbackRow{}
	for rows.Next() {
		var r ScreenFallbackRow
		if err := rows.Scan(
			&r.ShapeHash, &r.Agent, &r.AgentVersion, &r.Rule, &r.FailLine, &r.FailIndex, &r.FailShape, &r.ShapesJSON, &r.Lines,
			&r.FirstSeenAtMs, &r.LastSeenAtMs, &r.HitCount, &r.UserCount,
			&r.LastUserID, &r.LastHostID, &r.LastHostName, &r.NotifiedMilestone,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetScreenFallback returns one retained fallback shape and its zero-filled daily
// counts for the last dailyDays UTC days (oldest to newest), or ErrNotFound.
func (s *Store) GetScreenFallback(ctx context.Context, shapeHash string, maxAge time.Duration, dailyDays int, now time.Time) (*ScreenFallbackRow, []ScreenFallbackDailyCount, error) {
	if now.IsZero() {
		now = s.now()
	}
	userCountExpr := `(SELECT COUNT(*) FROM screen_fallback_users u WHERE u.shape_hash = f.shape_hash)`
	var args []any
	var cutoff int64
	if maxAge > 0 {
		cutoff = now.Add(-maxAge).UnixMilli()
		userCountExpr = `(SELECT COUNT(*) FROM screen_fallback_users u WHERE u.shape_hash = f.shape_hash AND u.last_seen_at >= ?)`
		args = append(args, cutoff)
	}
	query := `SELECT
		f.shape_hash, f.agent, f.agent_version, f.rule, f.fail_line, f.fail_index, f.fail_shape, f.shapes_json, f.lines,
		f.first_seen_at, f.last_seen_at, f.hit_count,
		` + userCountExpr + ` AS user_count,
		f.last_user_id, f.last_host_id, f.last_host_name, f.notified_milestone
		FROM screen_fallbacks f WHERE f.shape_hash = ?`
	args = append(args, shapeHash)
	if maxAge > 0 {
		query += ` AND f.last_seen_at >= ?`
		args = append(args, cutoff)
	}
	var r ScreenFallbackRow
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&r.ShapeHash, &r.Agent, &r.AgentVersion, &r.Rule, &r.FailLine, &r.FailIndex, &r.FailShape, &r.ShapesJSON, &r.Lines,
		&r.FirstSeenAtMs, &r.LastSeenAtMs, &r.HitCount, &r.UserCount,
		&r.LastUserID, &r.LastHostID, &r.LastHostName, &r.NotifiedMilestone,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}

	if dailyDays <= 0 {
		dailyDays = 14
	}
	todayUTC := now.UTC().Truncate(24 * time.Hour)
	startDay := todayUTC.AddDate(0, 0, -(dailyDays - 1)).Format("2006-01-02")

	dRows, err := s.db.QueryContext(ctx,
		`SELECT day, hit_count FROM screen_fallback_daily
		 WHERE shape_hash = ? AND day >= ?
		 ORDER BY day ASC`,
		shapeHash, startDay,
	)
	if err != nil {
		return nil, nil, err
	}
	defer dRows.Close()
	byDay := make(map[string]int64, dailyDays)
	for dRows.Next() {
		var day string
		var cnt int64
		if err := dRows.Scan(&day, &cnt); err != nil {
			return nil, nil, err
		}
		byDay[day] = cnt
	}
	if err := dRows.Err(); err != nil {
		return nil, nil, err
	}

	daily := make([]ScreenFallbackDailyCount, 0, dailyDays)
	for i := dailyDays - 1; i >= 0; i-- {
		day := todayUTC.AddDate(0, 0, -i).Format("2006-01-02")
		daily = append(daily, ScreenFallbackDailyCount{
			Day:   day,
			Count: byDay[day],
		})
	}
	return &r, daily, nil
}

// PruneScreenFallbacks removes shapes not seen within maxAge, evicts the least
// recently seen shapes beyond maxShapes, and cleans up orphaned/expired daily
// and user rows.
func (s *Store) PruneScreenFallbacks(ctx context.Context, now time.Time, maxAge time.Duration, maxShapes int) (int64, error) {
	if now.IsZero() {
		now = s.now()
	}
	var removed int64
	if maxAge > 0 {
		cutoff := now.Add(-maxAge).UnixMilli()
		res, err := s.db.ExecContext(ctx, `DELETE FROM screen_fallbacks WHERE last_seen_at < ?`, cutoff)
		if err != nil {
			return removed, err
		}
		if n, err := res.RowsAffected(); err == nil {
			removed += n
		}
		dayCutoff := now.UTC().Add(-maxAge).Format("2006-01-02")
		if _, err := s.db.ExecContext(ctx, `DELETE FROM screen_fallback_daily WHERE day < ?`, dayCutoff); err != nil {
			return removed, err
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM screen_fallback_users WHERE last_seen_at < ?`, cutoff); err != nil {
			return removed, err
		}
	}
	if maxShapes > 0 {
		res, err := s.db.ExecContext(ctx,
			`DELETE FROM screen_fallbacks
			 WHERE shape_hash NOT IN (
				 SELECT shape_hash FROM screen_fallbacks
				 ORDER BY last_seen_at DESC, shape_hash ASC
				 LIMIT ?
			 )`, maxShapes)
		if err != nil {
			return removed, err
		}
		if n, err := res.RowsAffected(); err == nil {
			removed += n
		}
	}
	// Defensive orphan cleanup in case a DB connection lacked foreign_keys=ON.
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM screen_fallback_daily WHERE shape_hash NOT IN (SELECT shape_hash FROM screen_fallbacks)`,
	); err != nil {
		return removed, err
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM screen_fallback_users WHERE shape_hash NOT IN (SELECT shape_hash FROM screen_fallbacks)`,
	); err != nil {
		return removed, err
	}
	return removed, nil
}

// ClearScreenFallbacks deletes all persisted screen-fallback shapes, daily counts,
// and user associations, returning the number of shape rows removed.
func (s *Store) ClearScreenFallbacks(ctx context.Context) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM screen_fallback_daily`); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM screen_fallback_users`); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM screen_fallbacks`)
	if err != nil {
		return 0, err
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return deleted, nil
}
