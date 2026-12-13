package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Visit 是一次访客会话：同一访客在分享页内连续浏览会复用同一条记录。
// 访客归属于具体的分享链接，因此同时带出分享密码用于展示对应链接。
type Visit struct {
	ID         string
	ShareID    string
	RepoID     int64
	IP         string
	Province   string
	UserAgent  string
	StartedAt  time.Time
	LastSeenAt time.Time
	DurationMS int64
	PageViews  int64
	RepoName   string
	OwnerName  string
	Password   sql.NullString
}

// CreateVisit 新建访客记录，起始时间与最近活跃时间都记为 now。
func (s *Store) CreateVisit(ctx context.Context, id, shareID string, repoID int64, ip, province, userAgent string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO visits (id, share_id, repo_id, ip, province, user_agent, started_at, last_seen_at, duration_ms, page_views)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 1)`,
		id, shareID, repoID, ip, province, userAgent, now.Unix(), now.Unix(),
	)
	return err
}

// TouchVisit 更新访客的最近活跃时间；只有距上次活跃超过 viewGap 才累加浏览次数，
// 避免同一访客在短时间内反复刷新把浏览次数撑大。
func (s *Store) TouchVisit(ctx context.Context, id string, now time.Time, viewGap time.Duration) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE visits
		 SET last_seen_at = ?,
		     page_views = page_views + CASE WHEN ? - last_seen_at >= ? THEN 1 ELSE 0 END
		 WHERE id = ?`,
		now.Unix(), now.Unix(), int64(viewGap/time.Second), id)
	return err
}

// RecentVisitByIP 查找同一分享下同一 IP 在 since 之后仍然活跃的最近访客记录，
// 没有匹配时返回空字符串，让调用方新建记录。
func (s *Store) RecentVisitByIP(ctx context.Context, shareID, ip string, since time.Time) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM visits
		 WHERE share_id = ? AND ip = ? AND last_seen_at >= ?
		 ORDER BY last_seen_at DESC, rowid DESC
		 LIMIT 1`, shareID, ip, since.Unix()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// AddVisitDuration 累加访客在当前页面的活跃时长（毫秒）。
func (s *Store) AddVisitDuration(ctx context.Context, id string, deltaMS int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE visits SET duration_ms = duration_ms + ?, last_seen_at = ? WHERE id = ?`,
		deltaMS, now.Unix(), id)
	return err
}

// MoveVisitShare 把一条访客记录从旧分享改挂到同一仓库的新分享，
// 并在 SQL 中校验仓库归属，避免跨仓库篡改。
func (s *Store) MoveVisitShare(ctx context.Context, visitID, fromShareID, toShareID string, ownerID int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE visits SET share_id = ?
		 WHERE id = ? AND share_id = ?
		   AND repo_id IN (SELECT id FROM repos WHERE owner_id = ?)`,
		toShareID, visitID, fromShareID, ownerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteVisit 永久删除一条访客记录，并在 SQL 中校验该记录属于指定用户。
func (s *Store) DeleteVisit(ctx context.Context, ownerID int64, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM visits
		 WHERE id = ? AND repo_id IN (SELECT id FROM repos WHERE owner_id = ?)`,
		id, ownerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListVisitsByOwner 列出用户名下所有分享的访客记录，可按开始时间正序或倒序返回。
// 每条记录都带出所属分享的密码，便于在控制台区分同一仓库的不同分享链接。
func (s *Store) ListVisitsByOwner(ctx context.Context, ownerID int64, limit int, ascending bool) ([]Visit, error) {
	order := "DESC"
	if ascending {
		order = "ASC"
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT v.id, v.share_id, v.repo_id, v.ip, v.province, v.user_agent,
		        v.started_at, v.last_seen_at, v.duration_ms, v.page_views,
		        r.name, u.username, s.password
		 FROM visits v
		 JOIN repos r ON r.id = v.repo_id
		 JOIN users u ON u.id = r.owner_id
		 JOIN shares s ON s.id = v.share_id
		 WHERE r.owner_id = ?
		 ORDER BY v.started_at `+order+`, v.rowid `+order+`
		 LIMIT ?`, ownerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var visits []Visit
	for rows.Next() {
		var v Visit
		var started, lastSeen int64
		if err := rows.Scan(
			&v.ID, &v.ShareID, &v.RepoID, &v.IP, &v.Province, &v.UserAgent,
			&started, &lastSeen, &v.DurationMS, &v.PageViews,
			&v.RepoName, &v.OwnerName, &v.Password,
		); err != nil {
			return nil, err
		}
		v.StartedAt = time.Unix(started, 0)
		v.LastSeenAt = time.Unix(lastSeen, 0)
		visits = append(visits, v)
	}
	return visits, rows.Err()
}
