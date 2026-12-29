package ledger

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	StatusPending             = "pending"
	StatusSettled             = "settled"
	StatusCancelled           = "cancelled"
	StatusExpired             = "expired"
	StatusRejectedByGuardrail = "rejected_by_guardrail"
	StatusApprovalRequired    = "approval_required"
)

type Job struct {
	JobID        string `json:"job_id"`
	Counterparty string `json:"counterparty_pubkey"`
	Direction    string `json:"direction"` // "outgoing" or "incoming"
	AmountSats   int64  `json:"amount_sats"`
	PaymentHash  string `json:"payment_hash"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	CreatedAt    int64  `json:"created_at"`
	SettledAt    int64  `json:"settled_at"`
}

type PeerRule struct {
	PubKey           string
	Status           string // "", "trusted", "blocked"
	Failures         int
	QuarantinedUntil int64
}

// Store wraps the pod's local SQLite ledger (WAL mode, pure Go).
type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
		PRAGMA journal_mode=WAL;
		CREATE TABLE IF NOT EXISTS jobs (
			job_id              TEXT PRIMARY KEY,
			counterparty_pubkey TEXT NOT NULL,
			direction           TEXT NOT NULL,
			amount_sats         INTEGER NOT NULL,
			payment_hash        TEXT NOT NULL DEFAULT '',
			status              TEXT NOT NULL,
			reason              TEXT NOT NULL DEFAULT '',
			created_at          INTEGER NOT NULL,
			settled_at          INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS seen_requests (
			event_id      TEXT PRIMARY KEY,
			sender_pubkey TEXT NOT NULL,
			job_id        TEXT NOT NULL,
			replied_at    INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS peer_rules (
			pubkey            TEXT PRIMARY KEY,
			status            TEXT NOT NULL DEFAULT '',
			failures          INTEGER NOT NULL DEFAULT 0,
			quarantined_until INTEGER NOT NULL DEFAULT 0
		);
		CREATE TABLE IF NOT EXISTS meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);
	`)
	return err
}

func (s *Store) RecordJob(j Job) error {
	if j.CreatedAt == 0 {
		j.CreatedAt = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`INSERT INTO jobs (job_id, counterparty_pubkey, direction, amount_sats, payment_hash, status, reason, created_at, settled_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.JobID, j.Counterparty, j.Direction, j.AmountSats, j.PaymentHash, j.Status, j.Reason, j.CreatedAt, j.SettledAt,
	)
	return err
}

func (s *Store) UpdateJobStatus(jobID, status, reason string) error {
	settledAt := int64(0)
	if status == StatusSettled {
		settledAt = time.Now().Unix()
	}
	_, err := s.db.Exec(
		`UPDATE jobs SET status = ?, reason = ?, settled_at = CASE WHEN ? > 0 THEN ? ELSE settled_at END WHERE job_id = ?`,
		status, reason, settledAt, settledAt, jobID,
	)
	return err
}

func (s *Store) HasJob(jobID string) (bool, error) {
	var exists int
	err := s.db.QueryRow(`SELECT 1 FROM jobs WHERE job_id = ?`, jobID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists == 1, err
}

func (s *Store) ListJobs(limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(
		`SELECT job_id, counterparty_pubkey, direction, amount_sats, payment_hash, status, reason, created_at, settled_at
		 FROM jobs ORDER BY created_at DESC, rowid DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		if err := rows.Scan(&j.JobID, &j.Counterparty, &j.Direction, &j.AmountSats, &j.PaymentHash, &j.Status, &j.Reason, &j.CreatedAt, &j.SettledAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) SumSpendSince(sinceUnix int64) (int64, error) {
	var total int64
	err := s.db.QueryRow(
		`SELECT COALESCE(SUM(amount_sats), 0) FROM jobs
		 WHERE direction = 'outgoing' AND status IN ('pending', 'settled') AND created_at >= ?`,
		sinceUnix,
	).Scan(&total)
	return total, err
}

func (s *Store) SumInFlight() (int64, error) {
	var total int64
	err := s.db.QueryRow(
		`SELECT COALESCE(SUM(amount_sats), 0) FROM jobs WHERE direction = 'outgoing' AND status = 'pending'`,
	).Scan(&total)
	return total, err
}

// MarkRequestSeen records an incoming handshake event ID atomically; returns false if already seen.
func (s *Store) MarkRequestSeen(eventID, senderPubKey, jobID string) (bool, error) {
	res, err := s.db.Exec(
		`INSERT OR IGNORE INTO seen_requests (event_id, sender_pubkey, job_id, replied_at) VALUES (?, ?, ?, ?)`,
		eventID, senderPubKey, jobID, time.Now().Unix(),
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) GetPeerRule(pubKey string) (PeerRule, error) {
	var r PeerRule
	r.PubKey = pubKey
	err := s.db.QueryRow(
		`SELECT status, failures, quarantined_until FROM peer_rules WHERE pubkey = ?`, pubKey,
	).Scan(&r.Status, &r.Failures, &r.QuarantinedUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return r, nil
	}
	return r, err
}

func (s *Store) SetPeerRule(pubKey, status string) error {
	_, err := s.db.Exec(
		`INSERT INTO peer_rules (pubkey, status) VALUES (?, ?)
		 ON CONFLICT(pubkey) DO UPDATE SET status = excluded.status`,
		pubKey, status,
	)
	return err
}

// RecordPeerFailure increments failure count and quarantines for 24h after 3 consecutive failures.
func (s *Store) RecordPeerFailure(pubKey string, now time.Time) error {
	r, err := s.GetPeerRule(pubKey)
	if err != nil {
		return err
	}
	fails := r.Failures + 1
	qUntil := r.QuarantinedUntil
	if fails >= 3 {
		qUntil = now.Add(24 * time.Hour).Unix()
	}
	_, err = s.db.Exec(
		`INSERT INTO peer_rules (pubkey, status, failures, quarantined_until) VALUES (?, ?, ?, ?)
		 ON CONFLICT(pubkey) DO UPDATE SET failures = excluded.failures, quarantined_until = excluded.quarantined_until`,
		pubKey, r.Status, fails, qUntil,
	)
	return err
}

func (s *Store) ResetPeerFailures(pubKey string) error {
	_, err := s.db.Exec(`UPDATE peer_rules SET failures = 0, quarantined_until = 0 WHERE pubkey = ?`, pubKey)
	return err
}

func (s *Store) IsPaused() (bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'paused'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == "1", err
}

func (s *Store) SetPaused(paused bool) error {
	v := "0"
	if paused {
		v = "1"
	}
	_, err := s.db.Exec(
		`INSERT INTO meta (key, value) VALUES ('paused', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, v,
	)
	return err
}
