package main

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"pgunroll/internal/store"
)

const version = "v0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	if cmd == "version" || cmd == "--version" || cmd == "-v" {
		fmt.Println("pgunroll", version)
		return
	}

	if cmd == "log" {
		handleLog()
		return
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		fmt.Println("Error: DATABASE_URL is not set.")
		fmt.Println("Example: export DATABASE_URL=\"postgres://postgres:postgres@localhost:5432/mydb\"")
		os.Exit(1)
	}

	switch cmd {
	case "snap":
		start := time.Now()
		cp, err := store.CreateSnapshot(dbURL)
		if err != nil {
			fmt.Println("✖ Snapshot failed:", err)
			os.Exit(1)
		}
		fmt.Printf("✔ Saved checkpoint %s (%dms)\n", cp.ID, time.Since(start).Milliseconds())

	case "undo":
		state, err := store.LoadState()
		if err != nil || len(state.Checkpoints) == 0 {
			fmt.Println("Nothing to undo.")
			return
		}

		force, targetID, ok := parseUndoArgs(os.Args[2:])
		if !ok {
			fmt.Println("✖ Usage: pgunroll undo [--force] [<checkpoint_id> | --to <checkpoint_id>]")
			os.Exit(1)
		}

		targetIdx := state.ActiveIndex - 1
		if targetID != "" {
			targetIdx = findCheckpointIndex(state.Checkpoints, targetID)
			if targetIdx == -1 {
				fmt.Printf("✖ Checkpoint %s not found.\n", targetID)
				os.Exit(1)
			}
		} else if state.ActiveIndex == 0 {
			targetIdx = 0
		} else if targetIdx < 0 {
			fmt.Println("Already at the earliest checkpoint.")
			return
		}

		if targetIdx == 0 && !force {
			cp0 := state.Checkpoints[0]
			fmt.Printf("⚠ Restoring earliest checkpoint (%s, %s) will discard all changes made since it.\n", cp0.ID, cp0.CreatedAt)
			fmt.Print("  Continue? [y/N]: ")
			reader := bufio.NewReader(os.Stdin)
			answer, _ := reader.ReadString('\n')
			if strings.ToLower(strings.TrimSpace(answer)) != "y" {
				fmt.Println("Aborted.")
				return
			}
		}

		fmt.Printf("Rewinding %s to %s...\n", describeTarget(dbURL), state.Checkpoints[targetIdx].ID)
		start := time.Now()
		res, err := store.RestoreSnapshot(dbURL, targetIdx)
		if err != nil {
			fmt.Println("✖ Undo failed:", err)
			os.Exit(1)
		}
		fmt.Printf("✔ Restored PostgreSQL to %s (%.2fs)\n", res.Checkpoint.ID, time.Since(start).Seconds())
		fmt.Printf("  Previous state kept as %s\n", res.BackupDB)
		if res.StateErr != nil {
			fmt.Fprintf(os.Stderr, "⚠ Warning: DB restored, but failed updating state.json: %v\n", res.StateErr)
		}

	case "redo":
		state, err := store.LoadState()
		if err != nil || state.ActiveIndex >= len(state.Checkpoints)-1 {
			fmt.Println("Nothing to redo.")
			return
		}

		targetIdx := state.ActiveIndex + 1
		fmt.Printf("Fast-forwarding %s to %s...\n", describeTarget(dbURL), state.Checkpoints[targetIdx].ID)
		start := time.Now()
		res, err := store.RestoreSnapshot(dbURL, targetIdx)
		if err != nil {
			fmt.Println("✖ Redo failed:", err)
			os.Exit(1)
		}
		fmt.Printf("✔ Fast-forwarded PostgreSQL to %s (%.2fs)\n", res.Checkpoint.ID, time.Since(start).Seconds())
		fmt.Printf("  Previous state kept as %s\n", res.BackupDB)
		if res.StateErr != nil {
			fmt.Fprintf(os.Stderr, "⚠ Warning: DB restored, but failed updating state.json: %v\n", res.StateErr)
		}

	case "prune":
		dropBackups := hasFlag(os.Args[2:], "--yes")
		files, dbs, kept, err := store.PruneOrphans(dbURL, dropBackups)
		if err != nil {
			fmt.Println("✖ Prune failed:", err)
			os.Exit(1)
		}
		fmt.Printf("✔ Removed %d orphaned dump file(s).\n", files)
		if !dropBackups && len(dbs) > 0 {
			fmt.Printf("  Found %d backup database(s): %s\n", len(dbs), strings.Join(dbs, ", "))
			fmt.Println("  Run `pgunroll prune --yes` to drop older backup databases (newest is always preserved).")
		} else if dropBackups {
			if len(dbs) > 0 {
				fmt.Printf("✔ Dropped %d older backup database(s): %s\n", len(dbs), strings.Join(dbs, ", "))
			} else {
				fmt.Println("✔ No older backup databases to drop.")
			}
			if kept != "" {
				fmt.Printf("  Preserved newest backup database: %s\n", kept)
			}
		}

	default:
		printUsage()
		os.Exit(1)
	}
}

func parseUndoArgs(args []string) (force bool, targetID string, ok bool) {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--force" || args[i] == "-f":
			force = true
		case args[i] == "--to":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") || targetID != "" {
				return false, "", false
			}
			targetID = args[i+1]
			i++
		case !strings.HasPrefix(args[i], "-"):
			if targetID != "" {
				return false, "", false
			}
			targetID = args[i]
		default:
			return false, "", false
		}
	}
	return force, targetID, true
}

func hasFlag(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func describeTarget(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "database"
	}
	db := strings.TrimPrefix(u.Path, "/")
	return fmt.Sprintf("%s @ %s", db, u.Host)
}

func handleLog() {
	state, err := store.LoadState()
	if err != nil || len(state.Checkpoints) == 0 {
		fmt.Println("No checkpoints recorded yet. Run `pgunroll snap` to create one.")
		return
	}

	fmt.Println("Checkpoint History:")
	for i := len(state.Checkpoints) - 1; i >= 0; i-- {
		cp := state.Checkpoints[i]
		marker := "  "
		if i == state.ActiveIndex {
			marker = "→ "
		}
		fmt.Printf("%s%s  (%s)\n", marker, cp.ID, cp.CreatedAt)
	}
}

func findCheckpointIndex(list []store.Checkpoint, id string) int {
	for i, cp := range list {
		if cp.ID == id {
			return i
		}
	}
	return -1
}

func printUsage() {
	fmt.Println(`pgunroll — Local Ctrl+Z for PostgreSQL

Usage:
  pgunroll snap                             Create an immutable database checkpoint
  pgunroll log                              View checkpoint history and current HEAD
  pgunroll undo [--force] [<id>|--to <id>]  Rewind to previous or specific checkpoint
  pgunroll redo                             Step forward to a newer checkpoint
  pgunroll prune [--yes]                    Clean orphaned dumps (pass --yes to drop older backup DBs)
  pgunroll version                          Print CLI version`)
}
