# pgunroll

**Atomic Time Machine & Undo Button for AI Coding Agents (Claude Code, Cursor, Codex).**  
Roll back local files, Git state, and PostgreSQL databases in **one command**.

---

## Why `pgunroll`?

Existing AI coding checkpoints only revert text files—they **cannot** undo destructive bash commands, bad database migrations, `DROP TABLE`, or corrupted seed data in your local PostgreSQL database.

**`pgunroll` snapshots both your workspace files and your PostgreSQL state atomically**, letting you rewind everything in milliseconds when an AI agent makes a mistake.

### Key Features
- **Unified File + Database Snapshots:** Captures workspace files (including untracked/git-ignored files) alongside an instant PostgreSQL checkpoint.
- **One-Command Rewind:** Run `pgunroll undo` to restore both code and database state together.
- **Zero-Config Agent Hooks:** Integrates seamlessly with **Claude Code** (`PreToolUse`), **Cursor**, **Codex**, and any CLI agent.
- **Non-Destructive Timeline:** Inspect diffs and rewind to any previous checkpoint (`pgunroll log`, `pgunroll diff`).

---

## Quickstart

### 1. Initialize in your project
```bash
pgunroll init --db "postgres://user:pass@localhost:5432/mydb"
```

### 2. Run your AI agent safely
```bash
pgunroll run -- claude
```

### 3. Rewind any mistake
```bash
pgunroll undo
```

---

## Roadmap
- [x] Project setup & core architecture
- [ ] Fast local file & Git shadow-tree snapshots
- [ ] Instant PostgreSQL template/clone checkpoints
- [ ] Claude Code & Cursor automatic hook installer (`pgunroll init`)
- [ ] Terminal UI timeline (`pgunroll log`)

---

## Contributing
Contributions are welcome! Feel free to open an issue or submit a pull request.

## License
MIT © [pgunroll](https://github.com/pgunroll/pgunroll)
