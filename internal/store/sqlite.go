// Package store keeps geohunt's local state in a pure-Go SQLite database:
// a TTL cache for OpenStreetMap / Overpass / Open-Meteo responses and the log
// of past scans shown by `geohunt history`.
package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database.
type Store struct {
	db   *sql.DB
	Path string
}

// ScanRecord is one row of the scan history.
type ScanRecord struct {
	ID             int64     `json:"id"`
	Input          string    `json:"input"`
	StartedAt      time.Time `json:"started_at"`
	FinishedAt     time.Time `json:"finished_at"`
	Tier           int       `json:"tier"`
	Model          string    `json:"model"`
	CandidateCount int       `json:"candidate_count"`
	TopCandidate   string    `json:"top_candidate"`
	TopLat         float64   `json:"top_lat"`
	TopLng         float64   `json:"top_lng"`
	ReportPath     string    `json:"report_path"`
	CandidatesJSON string    `json:"candidates_json"`
}

// DefaultPath is the platform cache location of the database.
func DefaultPath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "geohunt", "geohunt.db"), nil
}

// Open opens (or creates) the database at path. An empty path uses DefaultPath.
func Open(path string) (*Store, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	statements := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA busy_timeout=5000;`,
		`CREATE TABLE IF NOT EXISTS cache (
			key TEXT PRIMARY KEY,
			value BLOB NOT NULL,
			expires_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS scans (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			input TEXT NOT NULL,
			started_at INTEGER NOT NULL,
			finished_at INTEGER NOT NULL,
			tier INTEGER NOT NULL,
			model TEXT NOT NULL,
			candidate_count INTEGER NOT NULL,
			top_candidate TEXT NOT NULL DEFAULT '',
			top_lat REAL NOT NULL DEFAULT 0,
			top_lng REAL NOT NULL DEFAULT 0,
			report_path TEXT NOT NULL DEFAULT '',
			candidates_json TEXT NOT NULL DEFAULT '[]'
		);`,
		`CREATE INDEX IF NOT EXISTS scans_started ON scans(started_at DESC);`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	_, _ = db.Exec(`DELETE FROM cache WHERE expires_at < ?`, time.Now().Unix())
	return &Store{db: db, Path: path}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// GetCache returns a cached value when it is still fresh.
func (s *Store) GetCache(key string) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	var value []byte
	var expires int64
	err := s.db.QueryRow(`SELECT value, expires_at FROM cache WHERE key = ?`, key).Scan(&value, &expires)
	if err != nil || time.Now().Unix() > expires {
		return nil, false
	}
	return value, true
}

// PutCache stores a value with a time-to-live.
func (s *Store) PutCache(key string, value []byte, ttl time.Duration) error {
	if s == nil {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO cache(key, value, expires_at) VALUES(?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, expires_at = excluded.expires_at`,
		key, value, time.Now().Add(ttl).Unix(),
	)
	return err
}

// SaveScan records a finished scan.
func (s *Store) SaveScan(rec ScanRecord) (int64, error) {
	if s == nil {
		return 0, nil
	}
	res, err := s.db.Exec(
		`INSERT INTO scans(input, started_at, finished_at, tier, model, candidate_count,
			top_candidate, top_lat, top_lng, report_path, candidates_json)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.Input, rec.StartedAt.Unix(), rec.FinishedAt.Unix(), rec.Tier, rec.Model,
		rec.CandidateCount, rec.TopCandidate, rec.TopLat, rec.TopLng, rec.ReportPath, rec.CandidatesJSON,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// RecentScans returns the newest scans first.
func (s *Store) RecentScans(limit int) ([]ScanRecord, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.db.Query(
		`SELECT id, input, started_at, finished_at, tier, model, candidate_count,
			top_candidate, top_lat, top_lng, report_path, candidates_json
		 FROM scans ORDER BY started_at DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ScanRecord
	for rows.Next() {
		var rec ScanRecord
		var started, finished int64
		if err := rows.Scan(&rec.ID, &rec.Input, &started, &finished, &rec.Tier, &rec.Model,
			&rec.CandidateCount, &rec.TopCandidate, &rec.TopLat, &rec.TopLng,
			&rec.ReportPath, &rec.CandidatesJSON); err != nil {
			return nil, err
		}
		rec.StartedAt = time.Unix(started, 0)
		rec.FinishedAt = time.Unix(finished, 0)
		out = append(out, rec)
	}
	return out, rows.Err()
}
