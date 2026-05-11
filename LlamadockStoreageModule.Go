package storage

import (
	"database/sql"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

//
// EMBEDDED MIGRATIONS
//

//go:embed migrations/*.sql
var migrationFS embed.FS

//
// STORAGE
//

type Storage struct {
	db *sql.DB
	mu sync.RWMutex
}

type Config struct {
	Path string
}

func DefaultConfig() Config {
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{
			Path: "./data/llamadock.db",
		}
	}

	return Config{
		Path: filepath.Join(
			home,
			".local",
			"share",
			"llamadock",
			"llamadock.db",
		),
	}
}

func New(cfg Config) (*Storage, error) {
	if err := ensureDirectories(cfg.Path); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite3", cfg.Path)
	if err != nil {
		return nil, err
	}

	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(time.Hour)

	storage := &Storage{
		db: db,
	}

	if err := storage.configure(); err != nil {
		return nil, err
	}

	if err := storage.migrate(); err != nil {
		return nil, err
	}

	return storage, nil
}

func (s *Storage) configure() error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA temp_store=MEMORY;",
		"PRAGMA cache_size=-20000;",
	}

	for _, pragma := range pragmas {
		if _, err := s.db.Exec(pragma); err != nil {
			return err
		}
	}

	return nil
}

func (s *Storage) migrate() error {
	schemas := []string{
		"migrations/001_models.sql",
		"migrations/002_profiles.sql",
		"migrations/003_runtime_history.sql",
		"migrations/004_settings.sql",
	}

	for _, file := range schemas {
		data, err := migrationFS.ReadFile(file)
		if err != nil {
			return err
		}

		if _, err := s.db.Exec(string(data)); err != nil {
			return fmt.Errorf(
				"migration failed [%s]: %w",
				file,
				err,
			)
		}
	}

	return nil
}

func (s *Storage) DB() *sql.DB {
	return s.db
}

func (s *Storage) Close() error {
	return s.db.Close()
}

//
// MODELS
//

type ModelRecord struct {
	ID           string
	Name         string
	Path         string
	Family       string
	Quantization string
	Parameters   string
	Architecture string
	SizeBytes    int64
	DiscoveredAt time.Time
}

func (s *Storage) SaveModel(model ModelRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	query := `
	INSERT INTO models (
		id,
		name,
		path,
		family,
		quantization,
		parameters,
		architecture,
		size_bytes,
		discovered_at
	)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(path) DO UPDATE SET
		name=excluded.name,
		family=excluded.family,
		quantization=excluded.quantization,
		parameters=excluded.parameters,
		architecture=excluded.architecture,
		size_bytes=excluded.size_bytes;
	`

	_, err := s.db.Exec(
		query,
		model.ID,
		model.Name,
		model.Path,
		model.Family,
		model.Quantization,
		model.Parameters,
		model.Architecture,
		model.SizeBytes,
		model.DiscoveredAt,
	)

	return err
}

func (s *Storage) ListModels() ([]ModelRecord, error) {
	rows, err := s.db.Query(`
		SELECT
			id,
			name,
			path,
			family,
			quantization,
			parameters,
			architecture,
			size_bytes,
			discovered_at
		FROM models
		ORDER BY discovered_at DESC
	`)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var models []ModelRecord

	for rows.Next() {
		var m ModelRecord

		err := rows.Scan(
			&m.ID,
			&m.Name,
			&m.Path,
			&m.Family,
			&m.Quantization,
			&m.Parameters,
			&m.Architecture,
			&m.SizeBytes,
			&m.DiscoveredAt,
		)

		if err != nil {
			return nil, err
		}

		models = append(models, m)
	}

	return models, nil
}

//
// PROFILES
//

type ProfileRecord struct {
	Name      string
	JSON      string
	UpdatedAt time.Time
}

func (s *Storage) SaveProfile(profile ProfileRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	query := `
	INSERT INTO profiles (
		name,
		json,
		updated_at
	)
	VALUES (?, ?, ?)
	ON CONFLICT(name) DO UPDATE SET
		json=excluded.json,
		updated_at=excluded.updated_at;
	`

	_, err := s.db.Exec(
		query,
		profile.Name,
		profile.JSON,
		profile.UpdatedAt,
	)

	return err
}

func (s *Storage) ListProfiles() ([]ProfileRecord, error) {
	rows, err := s.db.Query(`
		SELECT
			name,
			json,
			updated_at
		FROM profiles
		ORDER BY updated_at DESC
	`)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var profiles []ProfileRecord

	for rows.Next() {
		var p ProfileRecord

		err := rows.Scan(
			&p.Name,
			&p.JSON,
			&p.UpdatedAt,
		)

		if err != nil {
			return nil, err
		}

		profiles = append(profiles, p)
	}

	return profiles, nil
}

//
// RUNTIME HISTORY
//

type RuntimeRecord struct {
	RuntimeID  string
	ModelName  string
	Profile    string
	StartedAt  time.Time
	StoppedAt  time.Time
	ExitCode   int
}

func (s *Storage) SaveRuntime(record RuntimeRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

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
		record.RuntimeID,
		record.ModelName,
		record.Profile,
		record.StartedAt,
		record.StoppedAt,
		record.ExitCode,
	)

	return err
}

//
// SETTINGS
//

func (s *Storage) SetSetting(key string, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	query := `
	INSERT INTO settings (
		key,
		value
	)
	VALUES (?, ?)
	ON CONFLICT(key) DO UPDATE SET
		value=excluded.value;
	`

	_, err := s.db.Exec(
		query,
		key,
		value,
	)

	return err
}

func (s *Storage) GetSetting(key string) (string, error) {
	row := s.db.QueryRow(`
		SELECT value
		FROM settings
		WHERE key = ?
	`, key)

	var value string

	if err := row.Scan(&value); err != nil {
		return "", err
	}

	return value, nil
}

//
// SETUP HELPERS
//

func ensureDirectories(dbPath string) error {
	dir := filepath.Dir(dbPath)

	return os.MkdirAll(dir, 0755)
}

//
// HEALTH
//

func (s *Storage) Ping() error {
	return s.db.Ping()
}
