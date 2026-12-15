# Architecture

This document describes the software design and runtime behavior of the system.

## System Overview

The system is a single binary written in Go.
The codebase is organized into four focused packages:
- `internal/ethol`: Domain client for ETHOL & CAS SSO (authentication, courses, presence engine, academic manager, scheduler, and HTTP transport).
- `internal/ha`: Self-contained Active-Standby leader election and UDP heartbeat transport.
- `internal/telegram`: Telegram Bot API client, rate limiting, long-polling, and inline keyboards.
- `internal/daemon`: Scanner loop, worker pool, attendance state persistence, and Telegram command dispatcher.
The program runs as a long-lived service or as a single-scan command.

## Component Diagram

```
+-------------------------------------------------------------------------+
|                              cmd/ethold                                 |
|                               (main.go)                                 |
+------------------------------------+------------------------------------+
                                     |
                                     v
+-------------------------------------------------------------------------+
|                         Scanner (Daemon Loop)                           |
|                                                                         |
|  +------------------+  +------------------+  +-----------------------+  |
|  |  Scan Scheduler  |  |   Worker Pool    |  | Telegram Command Bus  |  |
|  +------------------+  +------------------+  +-----------------------+  |
+----+-------------+--------------+-----------------+----------------+----+
     |             |              |                 |                |
     v             v              v                 v                v
+----------+ +-----------+ +--------------+ +---------------+ +-----------+
|   Auth   | |  Courses  | |   Presence   | |   Academic    | | Telegram  |
| Manager  | |  Manager  | |    Engine    | |    Manager    | | Notifier  |
+----+-----+ +-----+-----+ +------+-------+ +-------+-------+ +-----+-----+
     |             |              |                 |               |
     +-------------+--------------+-----------------+               |
                                  |                                 |
                                  v                                 v
                       +--------------------+             +------------------+
                       |    HTTP Client     |             | Telegram Bot API |
                       | (Cookie Jar + UA)  |             +------------------+
                       +----------+---------+
                                  |
                                  v
                       +--------------------+
                       |     ETHOL PENS     |
                       |    (Remote API)    |
                       +--------------------+
```

## Shared State and Persistence

The system uses a JSON file to store records of submitted attendance.
The `StateManager` component manages this file.
The default path is `attended_keys.json`.

```
+--------------------+      writes to temp file      +--------------------+
|    StateManager    | ----------------------------> |  attended_keys.tmp |
+--------------------+                               +---------+----------+
                                                               |
                                                          atomic rename
                                                               |
                                                               v
                                                     +--------------------+
                                                     | attended_keys.json |
                                                     +--------------------+
```

The file saves two types of data:
- A list of keys for completed attendance checks (`attended_keys`).
- Detailed metadata records (`records`) with time, lecturer, and course name.

The write operation uses a temporary file and an atomic rename.
This prevents data damage if the service stops during a write.

## Data Flow

A normal scan cycle follows these steps:

1. **Check Session:** The `Scanner` calls `AuthManager.EnsureSession()`.
   If the session expired, the manager refreshes or logs in again.
2. **Fetch Courses:** The `Scanner` calls `CourseManager.GetCourses()`.
   The manager returns cached courses or requests the list from ETHOL.
3. **Sort Queue:** The scanner checks the current timetable with `AcademicManager`.
   The scanner puts the active course at the front of the queue.
   The scanner randomizes the order of the other courses.
4. **Inspect Courses:** Workers check each course for an open attendance session.
   Workers add a small pause between checks to avoid rate limits.
5. **Submit Presence:** When a worker finds an open session with a new key:
   - The worker waits for a random delay between 2 and 10 seconds.
   - The worker sends the attendance request to the ETHOL API.
   - The worker saves the key in `StateManager`.
   - The worker sends a notification message through Telegram.

## Concurrency Model

The software uses standard Go concurrency primitives:

- **Worker Pool:** The scanner uses a channel of course items.
  A fixed number of worker goroutines read from this channel.
  The default worker count is 4.
- **Background Tasks:** Two goroutines run in the background when Telegram is active:
  - The Telegram command poller processes incoming user messages.
  - The notification poller checks ETHOL system alerts. On startup, it captures existing unread notifications as a baseline to suppress historical alerts. Presence scanning operates independently via schedule windows; `PRESENSI` system notifications are acknowledged without triggering scans or alerts. Task (`TUGAS`) and other system notifications send a Telegram alert.
- **Locks:**
  - `sync.RWMutex` guards cached data in `CourseManager` and `AcademicManager`.
  - `sync.Mutex` guards login calls and file write operations.
  - `atomic.Bool` stores the pause state of the scanner.

## High Availability (Active-Standby)

Ethold supports self-contained, two-node active-standby failover coordinated via UDP unicast heartbeats without any external dependency or shared database.

```
+-------------------+                          +-------------------+
| Node 1 (Leader)   |    UDP Heartbeats (2s)   | Node 2 (Standby)  |
|                   | -----------------------> |                   |
| - Scan loop active|                          | - Scan loop paused|
| - Bot poller on   | <----------------------- | - Bot poller off  |
| - CAS session open|                          | - CAS deferred    |
+-------------------+                          +-------------------+
```

### Lifecycle and Transitions
- **Leader:** Sends heartbeats every 2 seconds (`--ha-heartbeat-interval`). Unpauses the scanner, establishes the CAS SSO session, and starts the Telegram command and notification pollers.
- **Standby:** Sends heartbeats every 2 seconds and monitors the leader's pulse. Pauses the scan loop and defers CAS authentication until promotion to prevent session conflicts.
- **Failover:** If the leader misses heartbeats for 6 seconds (`--ha-failover-timeout`), the standby self-promotes to leader, logs in to CAS, loads local attendance state, and unpauses scanning.
- **Recovery:** A recovering leader that discovers the peer is already active leader immediately transitions to standby without interrupting the active instance.
- **Split-Brain Resolution:** If a network partition causes both nodes to assume leadership, both nodes exchange heartbeats once connectivity recovers. The node with higher numerical priority (or lexicographically higher bind address) self-demotes to standby within one heartbeat interval. Duplicate presence submissions during the partition return server messages containing `"sudah"`, which `PresenceEngine.Submit` accepts as already recorded.

### Runtime State Tracking & Telegram Reporting
The `Elector` maintains a thread-safe snapshot (`Status()`) containing peer heartbeat timing, peer role, peer priority, local and peer attendance state hashes, and synchronization status. When the daemon starts or promotes to leader, Telegram notifications include:
- **Standalone Mode:** Explicitly displays `🛡️ High Availability: Nonaktif (Standalone)` when HA is unconfigured.
- **Active HA Cluster:** Displays local role and priority, peer reachability with last heartbeat age, and state synchronization status (`Sinkron`, `Perbedaan terdeteksi`, or `Menunggu data peer`).

