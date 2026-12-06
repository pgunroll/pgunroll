package store

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	MetaDir   = ".pgunroll"
	StatePath = ".pgunroll/state.json"
)

type Checkpoint struct {
	ID        string `json:"id"`
	DumpPath  string `json:"dump_path"`
	CreatedAt string `json:"created_at"`
}

type State struct {
	ActiveIndex int          `json:"active_index"`
	Checkpoints []Checkpoint `json:"checkpoints"`
}

type RestoreResult struct {
	Checkpoint Checkpoint
	BackupDB   string
	StateErr   error
}

func CheckDependencies() error {
	for _, bin := range []string{"pg_dump", "pg_restore", "psql"} {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Errorf("required tool %q not found in PATH — please install PostgreSQL client tools", bin)
		}
	}
	return nil
}

func LoadState() (State, error) {
	data, err := os.ReadFile(StatePath)
	if os.IsNotExist(err) {
		return State{ActiveIndex: -1, Checkpoints: []Checkpoint{}}, nil
	}
	if err != nil {
		return State{}, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return State{}, err
	}
	return s, nil
}

func SaveState(s State) error {
	if err := os.MkdirAll(MetaDir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := StatePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, StatePath); err != nil {
		if removeErr := os.Remove(StatePath); removeErr != nil && !os.IsNotExist(removeErr) {
			return err
		}
		return os.Rename(tmpPath, StatePath)
	}
	return nil
}

func CreateSnapshot(dbURL string) (Checkpoint, error) {
	if err := CheckDependencies(); err != nil {
		return Checkpoint{}, err
	}
	if _, err := validateDatabaseURL(dbURL); err != nil {
		return Checkpoint{}, err
	}
	if err := os.MkdirAll(MetaDir, 0755); err != nil {
		return Checkpoint{}, err
	}

	id := fmt.Sprintf("snap_%d", time.Now().UnixNano())
	dumpPath := filepath.Join(MetaDir, id+".dump")

	cmd := exec.Command("pg_dump", "-Fc", "--no-owner", "-d", dbURL, "-f", dumpPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return Checkpoint{}, fmt.Errorf("pg_dump failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}

	state, err := LoadState()
	if err != nil {
		return Checkpoint{}, err
	}

	if state.ActiveIndex < len(state.Checkpoints)-1 {
		state.Checkpoints = state.Checkpoints[:state.ActiveIndex+1]
	}

	cp := Checkpoint{
		ID:        id,
		DumpPath:  dumpPath,
		CreatedAt: time.Now().Format(time.RFC3339),
	}

	state.Checkpoints = append(state.Checkpoints, cp)
	state.ActiveIndex = len(state.Checkpoints) - 1

	if err := SaveState(state); err != nil {
		return Checkpoint{}, err
	}
	return cp, nil
}

func RestoreSnapshot(dbURL string, targetIndex int) (RestoreResult, error) {
	if err := CheckDependencies(); err != nil {
		return RestoreResult{}, err
	}

	state, err := LoadState()
	if err != nil {
		return RestoreResult{}, err
	}
	if targetIndex < 0 || targetIndex >= len(state.Checkpoints) {
		return RestoreResult{}, fmt.Errorf("invalid checkpoint target")
	}

	cp := state.Checkpoints[targetIndex]
	if _, err := os.Stat(cp.DumpPath); err != nil {
		return RestoreResult{}, fmt.Errorf("snapshot archive missing at %s: %w", cp.DumpPath, err)
	}

	targetDB, adminURL, swapURL, err := deriveDatabaseURLs(dbURL, cp.ID)
	if err != nil {
		return RestoreResult{}, err
	}

	swapDB := "pgunroll_swap_" + cp.ID
	backupDB := fmt.Sprintf("pgunroll_prev_%d", time.Now().UnixNano())

	if err := dropDatabaseForce(adminURL, swapDB); err != nil {
		return RestoreResult{}, fmt.Errorf("could not clear stale swap DB %q: %w", swapDB, err)
	}

	if err := runSQL(adminURL, fmt.Sprintf(`CREATE DATABASE "%s";`, swapDB)); err != nil {
		return RestoreResult{}, fmt.Errorf("failed creating temp swap DB (check CREATEDB/superuser permission): %w", err)
	}

	restoreCmd := exec.Command("pg_restore", "--no-owner", "-d", swapURL, cp.DumpPath)
	if out, err := restoreCmd.CombinedOutput(); err != nil {
		_ = dropDatabaseForce(adminURL, swapDB)
		return RestoreResult{}, fmt.Errorf("pg_restore failed (live DB untouched): %s (%w)", strings.TrimSpace(string(out)), err)
	}

	if err := terminateConnections(adminURL, targetDB); err != nil {
		_ = dropDatabaseForce(adminURL, swapDB)
		return RestoreResult{}, fmt.Errorf("could not terminate active connections to %q (check Postgres role permissions): %w", targetDB, err)
	}

	if err := runSQL(adminURL, fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s";`, targetDB, backupDB)); err != nil {
		_ = dropDatabaseForce(adminURL, swapDB)
		return RestoreResult{}, fmt.Errorf("failed moving current DB aside (check DB ownership/superuser): %w", err)
	}
	if err := runSQL(adminURL, fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s";`, swapDB, targetDB)); err != nil {
		_ = runSQL(adminURL, fmt.Sprintf(`ALTER DATABASE "%s" RENAME TO "%s";`, backupDB, targetDB))
		return RestoreResult{}, fmt.Errorf("failed activating restored DB: %w", err)
	}

	state.ActiveIndex = targetIndex
	stateErr := SaveState(state)

	return RestoreResult{
		Checkpoint: cp,
		BackupDB:   backupDB,
		StateErr:   stateErr,
	}, nil
}

func PruneOrphans(dbURL string, dropBackups bool) (removedFiles int, droppedDBs []string, keptNewest string, err error) {
	if err := CheckDependencies(); err != nil {
		return 0, nil, "", err
	}
	_, adminURL, _, err := deriveDatabaseURLs(dbURL, "prune")
	if err != nil {
		return 0, nil, "", err
	}

	if _, err := os.Stat(StatePath); os.IsNotExist(err) {
		if hasDumpFiles(MetaDir) {
			return 0, nil, "", fmt.Errorf("state.json is missing while .dump files exist — refusing to prune to prevent data loss")
		}
	}

	state, err := LoadState()
	if err != nil {
		return 0, nil, "", err
	}
	if len(state.Checkpoints) == 0 && hasDumpFiles(MetaDir) {
		return 0, nil, "", fmt.Errorf("state.json has 0 checkpoints while .dump files exist — refusing to prune to prevent data loss")
	}

	activeDumps := make(map[string]bool)
	for _, cp := range state.Checkpoints {
		activeDumps[filepath.Base(cp.DumpPath)] = true
	}

	if entries, err := os.ReadDir(MetaDir); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".dump") && !activeDumps[entry.Name()] {
				if os.Remove(filepath.Join(MetaDir, entry.Name())) == nil {
					removedFiles++
				}
			}
		}
	}

	listCmd := exec.Command("psql", "-t", "-A", "-d", adminURL, "-c",
		`SELECT datname FROM pg_database WHERE datname LIKE 'pgunroll_prev_%';`)
	out, err := listCmd.CombinedOutput()
	if err != nil {
		return removedFiles, nil, "", fmt.Errorf("failed listing backup DBs: %w", err)
	}

	var backupDBs []string
	for _, dbName := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		dbName = strings.TrimSpace(dbName)
		if dbName != "" {
			backupDBs = append(backupDBs, dbName)
		}
	}

	sort.Strings(backupDBs)
	if len(backupDBs) > 0 {
		keptNewest = backupDBs[len(backupDBs)-1]
	}

	if !dropBackups {
		return removedFiles, backupDBs, keptNewest, nil
	}

	for _, dbName := range backupDBs {
		if dbName == keptNewest {
			continue
		}
		if err := dropDatabaseForce(adminURL, dbName); err == nil {
			droppedDBs = append(droppedDBs, dbName)
		}
	}
	return removedFiles, droppedDBs, keptNewest, nil
}

func hasDumpFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".dump") {
			return true
		}
	}
	return false
}

func validateDatabaseURL(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("invalid DATABASE_URL: %w", err)
	}
	targetDB := strings.TrimPrefix(u.Path, "/")
	if targetDB == "" {
		return "", fmt.Errorf("DATABASE_URL must include a database name")
	}
	if targetDB == "postgres" || targetDB == "template0" || targetDB == "template1" {
		return "", fmt.Errorf("refusing to operate on system database %q", targetDB)
	}
	return targetDB, nil
}

func deriveDatabaseURLs(rawURL string, snapID string) (targetDB, adminURL, swapURL string, err error) {
	targetDB, err = validateDatabaseURL(rawURL)
	if err != nil {
		return "", "", "", err
	}
	u, _ := url.Parse(rawURL)

	adminCopy := *u
	adminCopy.Path = "/postgres"

	swapCopy := *u
	swapCopy.Path = "/pgunroll_swap_" + snapID

	return targetDB, adminCopy.String(), swapCopy.String(), nil
}

func terminateConnections(adminURL string, dbName string) error {
	q := fmt.Sprintf(
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '%s' AND pid <> pg_backend_pid();`,
		strings.ReplaceAll(dbName, "'", "''"),
	)
	return runSQL(adminURL, q)
}

// dropDatabaseForce tries PG13+ WITH (FORCE), then falls back unconditionally to terminate+DROP
// (locale-independent for PG12). Note: only use on disposable swap/backup DBs, as fallback terminates connections.
func dropDatabaseForce(adminURL string, dbName string) error {
	if err := runSQL(adminURL, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE);`, dbName)); err == nil {
		return nil
	}
	if err := terminateConnections(adminURL, dbName); err != nil {
		return err
	}
	return runSQL(adminURL, fmt.Sprintf(`DROP DATABASE IF EXISTS "%s";`, dbName))
}

func runSQL(connURL string, query string) error {
	cmd := exec.Command("psql", "-v", "ON_ERROR_STOP=1", "-d", connURL, "-c", query)
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	if err != nil {
		return fmt.Errorf("%s: %w", outStr, err)
	}
	if strings.Contains(strings.ToUpper(outStr), "ERROR:") {
		return fmt.Errorf("psql reported error: %s", outStr)
	}
	return nil
}
