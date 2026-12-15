# Components

This document describes each module across the `internal/ethol`, `internal/ha`, `internal/telegram`, and `internal/daemon` packages.

## Module Summary

| Package | File | Primary Role |
|---|---|---|
| `internal/daemon` | `scanner.go` | Orchestrates background scanning, worker queues, and daemon lifecycle. |
| `internal/daemon` | `commands.go` | Routes and formats Telegram bot commands. |
| `internal/daemon` | `debug.go` | Handles the `/debug` Telegram command, reporting runtime diagnostics. |
| `internal/daemon` | `state.go` | Persists attendance keys and records to disk atomically. |
| `internal/ha` | `election.go` | Manages role state machine, promotion/demotion triggers, and tiebreaking. |
| `internal/ha` | `heartbeat.go` | Fixed-size binary heartbeat encode/decode and HMAC-SHA256 authentication. |
| `internal/telegram` | `telegram.go` | Sends messages and polls updates using the Telegram Bot API. |
| `internal/ethol` | `config.go` | Reads and parses `.env` files. |
| `internal/ethol` | `client.go` | Creates HTTP clients with browser fingerprints and cookie jars. |
| `internal/ethol` | `auth.go` | Executes CAS single sign-on and maintains active user sessions. |
| `internal/ethol` | `courses.go` | Fetches and caches student course registrations. |
| `internal/ethol` | `presence.go` | Checks course attendance status and submits attendance codes. |
| `internal/ethol` | `scheduler.go` | Calculates scan intervals based on Western Indonesia Time (WIB). |
| `internal/ethol` | `academic.go` | Academic manager struct, cache lifecycle, and common utilities. |
| `internal/ethol` | `academic_schedule.go` | Retrieves timetable schedules, matches active courses, and formats schedule views. |
| `internal/ethol` | `academic_exams.go` | Queries UTS/UAS exam schedules and formats exam timetables. |
| `internal/ethol` | `academic_tasks.go` | Queries course assignments, validates submission status, and formats task lists. |
| `internal/ethol` | `academic_materials.go` | Fetches lecture materials, video recordings, and formats material lists. |
| `internal/ethol` | `academic_announcements.go` | Fetches campus-wide announcements and formats bulletin updates. |
| `internal/ethol` | `academic_attendance.go` | Computes attendance statistics, retrieves class rosters, and formats recap data. |
| `internal/ethol` | `academic_notif.go` | Polls ETHOL notifications, marks items as read, and handles alert dispatch with ID and 24-hour content-based deduplication for assignments. |
| `internal/ethol` | `log.go` | Formats colored, neat CLI log output for `slog`. |

---

## 1. Config (`config.go`)

This file parses configuration key-value pairs from files.

### Key Types

- `Config`: Holds runtime configuration fields:
  - `Username string`
  - `Password string`
  - `TelegramToken string`
  - `TelegramChatID string`
  - `TelegramCommandThreadID int64`
  - `TelegramNotifThreadID int64`
  - `AutoPresence bool`
  - `InsecureAllowExpiredCert bool`
  - `StateRetentionDays int`
  - `NotifPollInterval time.Duration`
  - `HAPeer string`
  - `HABind string`
  - `HASecret string`
  - `HAPriority int`
  - `HAHeartbeatInterval time.Duration`
  - `HAFailoverTimeout time.Duration`

### Primary Functions

- `LoadConfig(path string, overrides ...Config) (*Config, error)`: Resolves configuration values with precedence (overrides > system environment variables > file at `path`), and validates required credentials.

---

## 2. HTTP Client (`client.go`)

This file configures the underlying HTTP transport for all network communication.

### Features

- **Cookie Jar:** Uses `net/http/cookiejar` so that all requests share session cookies.
- **Browser Profile:** Selects a realistic browser header profile on startup (Chrome, Firefox, Safari, or Edge) and rotates it periodically every 12–24 hours with jitter.
- **Header Injection:** Wraps transport with `headerTransport` to add `User-Agent`, `Accept-Language`, `Origin`, `Referer`, and `Sec-CH-UA` headers to target hosts.
- **Connection Pooling:** Configures up to 10 idle connections (6 per host), 45-second idle timeout, and 30-second total request timeout.
- **TLS Expiry Bypass (Optional):** When `InsecureAllowExpiredCert` is enabled, uses `VerifyConnection` to validate CA trust chain and hostname while tolerating expired certificates exclusively for `pens.ac.id` / `*.pens.ac.id`.

### Primary Functions

- `NewHTTPClient(cfg ...ClientConfig) (*http.Client, error)`: Returns a configured client instance with shared cookie jar and custom transport.

---

## 3. Authentication (`auth.go`)

This file manages the CAS login lifecycle.

### Key Types

- `UserInfo`: Represents the authenticated user:
  - `Nomor int`: Internal user number.
  - `Nama string`: Full name of the user.
  - `NipNrp string`: Academic identifier or NRP.
- `AuthManager`: Thread-safe manager that holds current credentials and active user data.

### Primary Functions

- `NewAuthManager(client, baseURL, username, password) *AuthManager`: Constructs a new manager.
- `(a *AuthManager) Login(ctx context.Context) (*UserInfo, error)`: Performs the 4-step CAS login flow.
- `(a *AuthManager) Relogin(ctx context.Context) (*UserInfo, error)`: Resets the cookie jar and performs a full login; used by `/relogin`.
- `(a *AuthManager) EnsureSession(ctx context.Context) error`: Refreshes session via `/api/auth/refresh` or triggers a new login.
- `(a *AuthManager) User() *UserInfo`: Returns the current user profile in a thread-safe manner.
- `RetryUnauthorized[T](ctx context.Context, refresh func(context.Context) error, fn func() (T, error)) (T, error)`: Runs `fn` and retries it once after calling `refresh` if `fn` returns `ErrUnauthorized`.

---

## 4. Courses (`courses.go`)

This file fetches enrolled courses and caches the results in memory.

### Key Types

- `Course`: Represents an academic course:
  - `Nomor int`: Course registration identifier.
  - `JenisSchema int`: Scheme category.
  - `KuliahAsal int`: Source course reference ID.
  - `Dosen string`: Name of the primary lecturer.
  - `NomorDosen any`: Numeric lecturer identifier for presensi queries.
  - `CourseName() string`: Method that parses polymorphic name fields into a string.
- `CourseManager`: Caches course lists using a configured time-to-live (TTL) duration.

### Primary Functions

- `NewCourseManager(client, baseURL, ttl) *CourseManager`: Creates the manager with the specified cache TTL.
- `(cm *CourseManager) GetCourses(ctx) ([]Course, error)`: Returns cached courses if fresh, or refreshes from API.
- `(cm *CourseManager) Refresh(ctx) ([]Course, error)`: Forces an update from `/api/kuliah`.
- `(cm *CourseManager) ActivePeriod(ctx) (year, semester int, error)`: Queries `/api/auth/config` for active term values.
- `(cm *CourseManager) CachedCourses() []Course`: Returns the current in-memory course list without a network call.
- `(cm *CourseManager) CachedCount() int`: Returns the number of cached courses.
- `(cm *CourseManager) CachedActivePeriod() (year, semester int, ok bool)`: Returns cached year/semester without a network call.
- `(cm *CourseManager) CacheAge() (time.Duration, bool)`: Returns how long ago the cache was last populated.

---

## 5. Presence Engine (`presence.go`)

This file inspects and submits course attendance.

### Key Types

- `PresenceEngine`: Handles attendance API communication.

### Primary Functions

- `NewPresenceEngine(client, baseURL) *PresenceEngine`: Constructs the engine.
- `(pe *PresenceEngine) CheckCourse(ctx, course) (key string, open bool, error)`: Calls `/api/presensi/aktif-kuliah`. Returns true when attendance is open.
- `(pe *PresenceEngine) Submit(ctx, course, key, studentID) (msg string, ok bool, error)`: Sends attendance submission to `/api/presensi/mahasiswa`.

---

## 6. Scheduler (`scheduler.go`)

This file manages schedule-driven scan timing based on class schedules and Western Indonesia Time (WIB, UTC+7).

### Scan Tiers

| Tier | Condition | Base Interval | Scope |
|---|---|---|---|
| Active Window | Inside class time window (`start - 15m` to `end + 20m`) | 60 seconds | Targeted course(s) only |
| Background Sweep | Outside active class windows | 15 minutes | All enrolled courses (ad-hoc catch) |

### Primary Functions

- `NowWIB() time.Time`: Returns the current time in the WIB timezone.
- `TodayDate(t time.Time) string`: Returns date formatted as `YYYY-MM-DD`.
- `ComputeScanWindows(items []ScheduleItem, courses []Course, day time.Time) []ScanWindow`: Calculates and merges active scan windows for a given day.
- `NextScanPlan(now time.Time, windows []ScanWindow) ScanPlan`: Computes scan target courses and wait duration for the next cycle.

---

## 7. Scanner (`scanner.go`)

This file orchestrates scanning operations, concurrency, and daemon lifecycle.

### Key Types

- `Scanner`: The central daemon coordinator.
- `ScannerStatus`: Snapshot struct containing operational metrics, memory stats, and scan counters.

### Primary Functions

- `NewScanner(auth, courses, presence, academic, state, notifier, concurrency) *Scanner`: Constructs a new scanner.
- `(s *Scanner) Run(ctx context.Context) error`: Executes the continuous loop until the context cancels.
- `(s *Scanner) ScanOnce(ctx context.Context) (int, error)`: Runs a single scan pass across all courses.
- `(s *Scanner) TryScanOnce(ctx context.Context) (int, bool, error)`: Non-blocking variant; returns `false` if a scan is already in progress.
- `(s *Scanner) ScanCourses(ctx context.Context, courses []Course) (int, error)`: Scans a specific subset of courses.
- `(s *Scanner) TryScanCourses(ctx context.Context, courses []Course) (int, bool, error)`: Non-blocking variant of `ScanCourses`.
- `(s *Scanner) Status() ScannerStatus`: Returns a snapshot of current operational metrics.
- `(s *Scanner) NotifyStarting(ctx context.Context, version string) error`: Sends an immediate "bot starting" notification to Telegram before CAS SSO authentication completes.
- `(s *Scanner) NotifyStartup(ctx context.Context, version string) error`: Sends daemon startup notification with runtime parameters to Telegram, editing the initial starting notification in-place when available.
- `(s *Scanner) SetHAStatusProvider(provider func() *telegram.HAStartupInfo)`: Registers a callback supplying runtime High Availability cluster information for startup and command reporting.
- `(s *Scanner) HAStatus() *telegram.HAStartupInfo`: Returns a thread-safe snapshot of the current HA cluster status if a provider is configured.

---

## 7.1 Telegram Commands (`commands.go`)

This file handles routing and response formatting for interactive Telegram bot commands.

### Primary Functions

- `(s *Scanner) HandleTelegramCommand(ctx context.Context, cmd string) string`: Routes and executes Telegram bot commands.

---

## 8. Academic Manager (`academic.go`, `academic_*.go`)

The academic module queries academic information including timetables, assignments, materials, videos, student rosters, and notifications. Logic is organized across specialized files within the `ethol` package:

- `academic.go`: Defines `AcademicManager`, cache containers, TTL cache invalidation, and common parsing utilities.
- `academic_schedule.go`: Queries class timetables, formats schedule views, and determines currently active courses by comparing clock ranges against current WIB time.
- `academic_exams.go`: Retrieves midterm (UTS) and final (UAS) examination schedules, sorting by date and formatting exam timetables.
- `academic_tasks.go`: Retrieves assignment lists across courses, checks individual student submission status, sorts by deadline, highlights urgent tasks, and formats task messages.
- `academic_materials.go`: Fetches downloadable lecture files and external video links for monitored courses, formatting them with HTML links.
- `academic_announcements.go`: Fetches official campus bulletins and important notifications, stripping HTML tags and formatting announcement views.
- `academic_attendance.go`: Queries official attendance dashboard stats (`stat-beranda-mahasiswa`) and course history (`riwayat`), calculates semester attendance percentages, and inspects live class attendance rosters.
- `academic_notif.go`: Manages background polling of ETHOL notifications, tracking seen IDs and applying 24-hour content-based deduplication for assignments and reminders to prevent duplicate alerts, and triggering callbacks on new presence, task, or other system notifications.

### Key Types

- `AcademicManager`: Central coordinator struct managing HTTP client, caches, and sync locks.
- `ScheduleItem`: Represents a scheduled class period.
- `ExamItem`: Represents an exam session with course, time window, room, and lecturer.
- `TaskItem`: Represents an assignment with due dates and submission state.
- `MaterialItem`: Represents course documents and lecture slides.
- `VideoItem`: Represents recorded lectures.
- `AnnouncementItem`: Represents campus administrative announcement bulletins.
- `RosterItem`: Contains attendee student ID and name.
- `AttendanceStats`: Contains semester and daily presence statistics.

### Primary Functions

- `NewAcademicManager(client, baseURL, cacheTTL) *AcademicManager`: Creates a new academic manager with shared caching.
- `(am *AcademicManager) GetSchedule(ctx, year, semester)`: Queries class schedules (`academic_schedule.go`).
- `(am *AcademicManager) GetActiveCourse(ctx, now, year, semester, courses)`: Determines the current course based on timetable (`academic_schedule.go`).
- `(am *AcademicManager) CachedActiveCourse(now, year, semester, courses)`: Non-network variant using the cached schedule only.
- `(am *AcademicManager) GetExams(ctx, year, semester, jenis)`: Queries exam items for UTS (1) or UAS (2) (`academic_exams.go`).
- `(am *AcademicManager) FormatExamsText(ctx, year, semester)`: Formats full exam timetable (`academic_exams.go`).
- `(am *AcademicManager) GetPendingTasks(ctx, courses)`: Fetches open assignments (`academic_tasks.go`).
- `(am *AcademicManager) GetCourseMaterials(ctx, courses)`: Fetches uploaded materials (`academic_materials.go`).
- `(am *AcademicManager) GetCourseVideos(ctx, courses)`: Fetches recorded videos (`academic_materials.go`).
- `(am *AcademicManager) GetAnnouncements(ctx)`: Fetches campus announcements (`academic_announcements.go`).
- `(am *AcademicManager) FormatAnnouncementsText(ctx)`: Formats campus announcements message (`academic_announcements.go`).
- `(am *AcademicManager) FormatAttendanceStatsText(ctx, now, year, semester, studentID, courses)`: Computes and formats attendance statistics (`academic_attendance.go`).
- `(am *AcademicManager) GetAttendanceRoster(ctx, course, key)`: Fetches attendees and absentees for a session (`academic_attendance.go`).
- `FormatRosterText(course, key, attendees, absentees, totalEnrolled)`: Standalone formatter for session attendee and absentee roster (`academic_attendance.go`).
- `(am *AcademicManager) FormatScheduleText(ctx, now, year, semester)`: Formats full schedule message (`academic_schedule.go`).
- `(am *AcademicManager) FormatTasksText(ctx, courses)`: Formats pending assignments message (`academic_tasks.go`).
- `(am *AcademicManager) FormatMaterialsText(ctx, courses)`: Formats materials and recorded video links (`academic_materials.go`).
- `(am *AcademicManager) InitNotificationBaseline(ctx)`: Snapshots existing unread notification IDs on startup without dispatching alerts (`academic_notif.go`).
- `(am *AcademicManager) StartNotificationPoller(ctx, interval, authFn, onPres, onTask, onOther)`: Periodically polls ETHOL notifications (`academic_notif.go`).
- `(am *AcademicManager) InvalidateAttendanceCache()`: Clears the attendance stats cache; called after a successful presence submission (`academic.go`).
- `(am *AcademicManager) CacheStats() AcademicCacheStats`: Returns entry counts for all in-memory caches (`academic.go`).

---

## 9. State Manager (`state.go`)

This file manages disk persistence for recorded attendance keys.

### Key Types

- `PresenceRecord`: Contains metadata for an attended session:
  - `Key string`
  - `CourseName string`
  - `Dosen string`
  - `Time string`
  - `Date string`
- `StateManager`: Manages in-memory maps and disk synchronization.

### Primary Functions

- `NewStateManager(path string, retentionDays ...int) (*StateManager, error)`: Loads existing state, verifies directory writability, and prunes records older than the retention threshold.
- `(sm *StateManager) Path() string`: Returns the configured state file path.
- `(sm *StateManager) Has(key string) bool`: Checks if a key was already recorded.
- `(sm *StateManager) Count() int`: Returns total count of recorded presence keys.
- `(sm *StateManager) CountWithPrefix(prefix string) int`: Returns count of keys matching date prefix.
- `(sm *StateManager) AddRecord(records ...PresenceRecord) error`: Adds records, prunes expired entries, and writes atomically to disk using a reusable buffered writer.
- `(sm *StateManager) RecordsWithPrefix(prefix string) []PresenceRecord`: Returns records matching a date prefix.
- `(sm *StateManager) Reload() error`: Reloads the state file from disk and applies retention pruning.
- `(sm *StateManager) Hash() uint64`: Returns a deterministic 64-bit FNV-1a hash of the stored keys.

---

## 10. Debug (`debug.go`)

This file handles the `/debug` Telegram command.

### Primary Functions

- `(s *Scanner) handleDebug(ctx context.Context) string`: Formats a full diagnostic report including:
  - Go runtime version, OS, architecture, PID, CPU count, goroutine count.
  - Memory statistics: `Alloc`, `TotalAlloc`, `Sys`, `HeapInuse`, `HeapObjects`, GC cycles.
  - Daemon state: uptime, concurrency, min/max delay and stagger ranges, scan mode, last scan time.
  - Storage: state file path, recorded key count, course cache stats, academic cache stats.
  - CAS session: currently authenticated user info.

---

## 11. Telegram Notifier (`telegram.go`)

This file interfaces with the Telegram Bot API.

### Key Types

- `TelegramNotifier`: Manages outgoing alerts and incoming command updates.
- `StartupInfo`: Holds runtime configuration, schedule parameters, and HA details for startup messages.
- `HAStartupInfo`: Holds High Availability runtime cluster details (role, priority, peer reachability, state hashes, sync status) for Telegram notifications.

### Primary Functions

- `NewTelegramNotifier(client, baseURL, token, chatID) *TelegramNotifier`: Creates the notifier.
- `(tn *TelegramNotifier) SendMessage(ctx, text string) error`: Sends an HTML formatted message.
- `(tn *TelegramNotifier) SendSilentMessage(ctx context.Context, text string) error`: Sends an HTML formatted message without notification sound (`disable_notification: true`).
- `(tn *TelegramNotifier) SendSilentMessageIDs(ctx context.Context, text string) ([]int64, error)`: Sends formatted message chunks without notification sound and returns their message IDs.
- `(tn *TelegramNotifier) SendSilentMessageToThread(ctx context.Context, text string, threadID int64) error`: Sends an HTML formatted message without notification sound to a specific topic thread.
- `(tn *TelegramNotifier) SendMessageIDs(ctx context.Context, text string) ([]int64, error)`: Sends formatted message chunks and returns their message IDs.
- `(tn *TelegramNotifier) SendMessageIDsWithMarkupToThread(ctx context.Context, text string, markup any, threadID int64) ([]int64, error)`: Sends formatted message chunks with optional Telegram reply markup to a specific thread and returns their message IDs.
- `(tn *TelegramNotifier) EditMessageText(ctx context.Context, messageID int64, text string, markup any) error`: Edits an existing message in-place using Telegram's `editMessageText` endpoint, maintaining inline keyboard buttons.
- `(tn *TelegramNotifier) SetInlineKeyboard(buttons [][]InlineButton)`: Configures an interactive inline keyboard (`InlineKeyboardMarkup`) attached to command replies, sending slash commands via `callback_query` without user message echoes.
- `(tn *TelegramNotifier) DeleteMessages(ctx context.Context, messageIDs []int64) error`: Deletes messages in batches of up to 100 using Telegram's `deleteMessages` endpoint.
- `(tn *TelegramNotifier) PinChatMessage(ctx context.Context, messageID int64) error`: Pins a message silently using Telegram's `pinChatMessage` endpoint. In direct chat mode, the active command response is pinned automatically to keep it accessible.
- `(tn *TelegramNotifier) NotifyPresenceSuccess(ctx, course, lecturer, key, msg) error`: Sends formatted attendance alerts.
- `(tn *TelegramNotifier) NotifyServerError(ctx context.Context, err error) error`: Sends silent server outage notification.
- `(tn *TelegramNotifier) NotifyServerRecovery(ctx context.Context) error`: Sends silent server recovery notification.
- `(tn *TelegramNotifier) NotifyAuthFailure(ctx context.Context, err error) error`: Sends authentication failure alert.
- `(tn *TelegramNotifier) NotifyStarting(ctx context.Context, info StartupInfo) (int64, error)`: Sends silent preliminary boot announcement.
- `(tn *TelegramNotifier) NotifyStartup(ctx context.Context, info StartupInfo) error`: Sends or edits daemon boot status and operational metadata alert silently.
- `(tn *TelegramNotifier) PollOnce(ctx context.Context, offset int64, handler func(ctx context.Context, cmd string) string) (int64, error)`: Fetches single update batch from Telegram API.
- `(tn *TelegramNotifier) StartCommandPoller(ctx, handler)`: Runs an update polling loop.

---

## 12. Log Handler (`log.go`)

This file implements a custom `slog.Handler` formatting records for terminal readability.

### Key Types

- `PrettyHandlerOptions`: Configures minimum level and color preferences (`NoColor`, `ForceColor`).
- `PrettyHandler`: Custom `slog.Handler` rendering compact timestamped, color-coded level badges and attributes.

### Primary Functions

- `NewPrettyHandler(w io.Writer, opts *PrettyHandlerOptions) *PrettyHandler`: Instantiates the CLI handler with auto-detected TTY and `NO_COLOR` support. ANSI colors are automatically suppressed when standard output is not a terminal (e.g. piped or Docker without `tty: true`).

---

## 13. High Availability (`election.go`, `heartbeat.go`)

This package provides two-node active-standby failover and cluster health coordination using UDP unicast heartbeats.

### Key Types

- `Role`: Cluster node role (`RoleLeader`, `RoleStandby`, `RoleUnknown`).
- `ElectorConfig`: Configuration specifying bind/peer addresses, cluster secret, priority, timeouts, hash function, and transition callbacks.
- `Elector`: Active-standby state machine managing UDP heartbeats and failover timers.
- `ElectorStatus`: Point-in-time snapshot of local and peer HA metrics, priority, heartbeat timestamps, and state synchronization status.
- `HeartbeatFrame`: Binary heartbeat payload containing magic bytes, epoch nanoseconds, role, priority, attendance state hash, and HMAC-SHA256 signature.

### Primary Functions

- `NewElector(cfg ElectorConfig) *Elector`: Instantiates the elector with sensible defaults.
- `(e *Elector) Run(ctx context.Context) error`: Starts the election lifecycle, heartbeat sender, receiver, and failover monitor loops.
- `(e *Elector) Status() ElectorStatus`: Returns a thread-safe snapshot of current HA status, peer reachability, and state synchronization.
- `(e *Elector) Role() Role`: Returns the current node role atomically.
- `(e *Elector) IsLeader() bool`: Reports whether the current node is the active cluster leader.
- `(e *Elector) Close() error`: Closes the underlying UDP connection and releases resources.
- `(f *HeartbeatFrame) Encode(secret string) []byte`: Serializes the frame into signed binary data.
- `DecodeHeartbeatFrame(data []byte, secret string) (*HeartbeatFrame, error)`: Validates and unpacks incoming heartbeat frames.

