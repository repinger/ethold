# Development Guide

This document describes how to develop, test, and contribute to the project.

## Requirements

You must install these tools on your development computer:
- Go version 1.27 or higher.
- Git.
- Node.js version 18 or higher with `npx` (optional, to manage AI agent skills).

## Project Structure

```
.
├── cmd/
│   └── ethold/
│       ├── main.go               # CLI flags and service initialization
│       ├── pprof_dev.go          # Dev-only pprof HTTP server (build tag: dev)
│       └── pprof_release.go      # No-op pprof stub (build tag: !dev)
├── internal/
│   ├── daemon/                   # Scanner loop, commands, state persistence
│   │   ├── commands.go
│   │   ├── debug.go
│   │   ├── dev_log.go
│   │   ├── dev_log_release.go
│   │   ├── scanner.go
│   │   └── state.go
│   ├── ethol/                    # ETHOL domain client, auth, academic, scheduler
│   │   ├── academic.go
│   │   ├── academic_announcements.go
│   │   ├── academic_attendance.go
│   │   ├── academic_exams.go
│   │   ├── academic_materials.go
│   │   ├── academic_notif.go
│   │   ├── academic_schedule.go
│   │   ├── academic_tasks.go
│   │   ├── auth.go
│   │   ├── client.go
│   │   ├── config.go
│   │   ├── courses.go
│   │   ├── dev_log.go            # Debug tracing (build tag: dev)
│   │   ├── dev_log_release.go    # No-op tracing (build tag: !dev)
│   │   ├── log.go                # Pretty CLI log handler
│   │   ├── presence.go
│   │   └── scheduler.go
│   ├── ha/                       # Active-standby leader election & heartbeats
│   │   ├── election.go
│   │   └── heartbeat.go
│   └── telegram/                 # Telegram Bot API client and long-polling
│       ├── dev_log.go
│       ├── dev_log_release.go
│       └── telegram.go
├── docs/                         # Technical documentation
├── go.mod
├── Dockerfile
└── docker-compose.yml
```

## Build Commands

Compile the executable into the current directory:
```bash
go build -o ethold ./cmd/ethold
```

Compile with development tracing enabled (forces debug log level, traces HTTP requests and Telegram commands):
```bash
go build -tags dev -o ethold ./cmd/ethold
```

Run static analysis checks:
```bash
go vet ./...
golangci-lint run ./...
golangci-lint run --build-tags dev ./...
go run golang.org/x/tools/cmd/deadcode@latest ./...
go run golang.org/x/tools/cmd/deadcode@latest -tags dev ./...
```

Format all Go source files:
```bash
go fmt ./...
```

## Running Tests

The test suite uses only standard library Go testing packages.
Tests do not require external databases or running ETHOL instances.

Run all tests with verbose output:
```bash
go test -v ./...
```

Run a specific test in the `internal/ethol` package:
```bash
go test -v -run TestCourseManager_GetCourses ./internal/ethol
```

Check code test coverage:
```bash
go test -cover ./...
```

## Running Benchmarks

Measure execution duration and heap allocations across critical paths:

Run all benchmarks:
```bash
go test -run='^$' -bench=. -benchmem ./...
```

Run a specific benchmark:
```bash
go test -run='^$' -bench=BenchmarkParseEnv -benchmem ./internal/ethol
```

## Agent Skills

The project uses agent skills for AI coding tools.
Git does not track the `.agents/` directory.
The `skills-lock.json` file records all pinned skills and their checksums.

Run this command to restore skills on a clean checkout:
```bash
npx skills experimental_install
```

## Coding Conventions

Adhere to these rules when making changes:
- Keep code organized within `internal/ethol`, `internal/ha`, `internal/telegram`, and `internal/daemon`.
- Minimize external dependencies. Use the Go standard library first.
- Write tests beside each source file using the `_test.go` naming convention.
- Use `t.TempDir()` to create isolated directories for state tests.
- Format commit messages following the standard 50/72 rule: `subsystem: imperative summary` (max 50 chars), body wrapped at 72 columns. Examples: `scanner: fix race on pause flag`, `docs: update api-reference`. This is **not** Conventional Commits format — no parenthesized scopes, no `feat:`/`fix:` prefixes.
- Keep commits small and bisectable. Each commit must be a single logical unit that compiles and passes tests independently; split refactors, features, and fixes across separate commits.
- Scan for and eliminate unused or dead code before merging changes. Verify both default and `-tags dev` builds with `deadcode` and `golangci-lint`. Avoid accumulating obsolete structs, fields, unused methods, or dead helpers. Code only referenced in tests belongs in `*_test.go`.
