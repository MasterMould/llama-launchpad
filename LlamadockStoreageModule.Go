package storage

import (
	"database/sql"
	_ "github.com/mattn/go-sqlite3"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const CurrentSchemaVersion = 1

type Store struct {
	db *sql.DB
	mu sync.RWMutex
}

type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type RuntimeHistory struct {
	ID          int64      `json:"id"`
	RuntimeID   string     `json:"runtime_id"`
	ModelName   string     `json:"model_name"`
	ProfileName string     `json:"profile_name"`
	StartedAt   time.Time  `json:"started_at"`
	StoppedAt   *time.Time `json:"stopped_at,omitempty"`
	ExitCode    *int       `json:"exit_code,omitempty"`
}

func OpenDefault() (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	base := filepath.Join(home, ".llamadock")

	err = os.MkdirAll(base, 0755)
	if err != nil {
		return nil, err
	}

	dbPath := filepath.Join(base, "llamadock.db")

	return Open(dbPath)
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}

	store := &Store{
		db: db,
	}

	if err := store.bootstrap(); err != nil {
		return nil, err
	}

	return store, nil
}

func (s *Store) bootstrap() error {
	if err := s.enablePragmas(); err != nil {
		return err
	}

	if err := s.createMetaTable(); err != nil {
		return err
	}

	version, err := s.schemaVersion()
	if err != nil {
		return err
	}

	if version == 0 {
		if err := s.initialMigration(); err != nil {
			return err
		}

		if err := s.setSchemaVersion(CurrentSchemaVersion); err != nil {
			return err
		}
	}

	if version < CurrentSchemaVersion {
		if err := s.runMigrations(version); err != nil {
			return err
		}
	}

	return s.seedDefaults()
}

func (s *Store) enablePragmas() error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA temp_store=MEMORY;",
		"PRAGMA busy_timeout=5000;",
	}

	for _, pragma := range pragmas {
		if _, err := s.db.Exec(pragma); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) createMetaTable() error {
	query := `
	CREATE TABLE IF NOT EXISTS schema_meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	`

	_, err := s.db.Exec(query)

	return err
}

func (s *Store) schemaVersion() (int, error) {
	query := `
	SELECT value
	FROM schema_meta
	WHERE key = 'schema_version'
	`

	var value string

	err := s.db.QueryRow(query).Scan(&value)
	if err == sql.ErrNoRows {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}

	var version int

	_, err = fmt.Sscanf(value, "%d", &version)

	return version, err
}

func (s *Store) setSchemaVersion(version int) error {
	query := `
	INSERT OR REPLACE INTO schema_meta (key, value)
	VALUES ('schema_version', ?)
	`

	_, err := s.db.Exec(query, fmt.Sprintf("%d", version))

	return err
}

func (s *Store) initialMigration() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}

	defer tx.Rollback()

	queries := []string{

		`
		CREATE TABLE IF NOT EXISTS models (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			path TEXT UNIQUE NOT NULL,

			family TEXT,
			quantization TEXT,
			parameters TEXT,
			architecture TEXT,

			size_bytes INTEGER,

			discovered_at DATETIME
		);
		`,

		`
		CREATE TABLE IF NOT EXISTS profiles (
			name TEXT PRIMARY KEY,
			json TEXT NOT NULL,
			updated_at DATETIME
		);
		`,

		`
		CREATE TABLE IF NOT EXISTS runtime_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,

			runtime_id TEXT,
			model_name TEXT,
			profile_name TEXT,

			started_at DATETIME,
			stopped_at DATETIME,

			exit_code INTEGER
		);
		`,

		`
		CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);
		`,
	}

	for _, q := range queries {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Store) runMigrations(current int) error {

	for version := current + 1; version <= CurrentSchemaVersion; version++ {

		switch version {

		case 1:
			// already handled by initial migration

		default:
			return fmt.Errorf(
				"unknown schema version: %d",
				version,
			)
		}

		if err := s.setSchemaVersion(version); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) seedDefaults() error {

	defaults := map[string]string{
		"scan_paths":      "[\"~/Downloads\",\"~/models\"]",
		"server_host":     "0.0.0.0",
		"default_port":    "8080",
		"telemetry":       "true",
		"auto_discovery":  "true",
		"theme":           "dark",
	}

	for key, value := range defaults {

		exists, err := s.settingExists(key)
		if err != nil {
			return err
		}

		if exists {
			continue
		}

		if err := s.SetSetting(key, value); err != nil {
			return err
		}
	}

	return nil
}

func (s *Store) settingExists(key string) (bool, error) {
	query := `
	SELECT COUNT(*)
	FROM settings
	WHERE key = ?
	`

	var count int

	err := s.db.QueryRow(query, key).Scan(&count)

	return count > 0, err
}

func (s *Store) SetSetting(key, value string) error {
	query := `
	INSERT OR REPLACE INTO settings (key, value)
	VALUES (?, ?)
	`

	_, err := s.db.Exec(query, key, value)

	return err
}

func (s *Store) GetSetting(key string) (string, error) {
	query := `
	SELECT value
	FROM settings
	WHERE key = ?
	`

	var value string

	err := s.db.QueryRow(query, key).Scan(&value)

	if err == sql.ErrNoRows {
		return "", nil
	}

	return value, err
}

func (s *Store) SaveProfile(name string, profile interface{}) error {

	data, err := json.MarshalIndent(profile, "", "  ")
	if err != nil {
		return err
	}

	query := `
	INSERT OR REPLACE INTO profiles (
		name,
		json,
		updated_at
	)
	VALUES (?, ?, ?)
	`

	_, err = s.db.Exec(
		query,
		name,
		string(data),
		time.Now(),
	)

	return err
}

func (s *Store) LoadProfile(name string, target interface{}) error {

	query := `
	SELECT json
	FROM profiles
	WHERE name = ?
	`

	var data string

	err := s.db.QueryRow(query, name).Scan(&data)
	if err != nil {
		return err
	}

	return json.Unmarshal([]byte(data), target)
}

func (s *Store) DeleteProfile(name string) error {
	query := `
	DELETE FROM profiles
	WHERE name = ?
	`

	_, err := s.db.Exec(query, name)

	return err
}

func (s *Store) ListProfiles() ([]string, error) {

	query := `
	SELECT name
	FROM profiles
	ORDER BY name ASC
	`

	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	result := []string{}

	for rows.Next() {

		var name string

		if err := rows.Scan(&name); err != nil {
			return nil, err
		}

		result = append(result, name)
	}

	return result, nil
}

func (s *Store) AddRuntimeHistory(entry RuntimeHistory) error {

	query := `
	INSERT INTO runtime_history (
		runtime_id,
		model_name,
		profile_name,
		started_at,
		stopped_at,
		exit_code
	)
	VALUES (?, ?, ?, ?, ?, ?)
	`

	_, err := s.db.Exec(
		query,
		entry.RuntimeID,
		entry.ModelName,
		entry.ProfileName,
		entry.StartedAt,
		entry.StoppedAt,
		entry.ExitCode,
	)

	return err
}

func (s *Store) Close() error {
	return s.db.Close()
}
