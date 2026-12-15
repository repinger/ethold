package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/repinger/ethold/internal/ethol"
	"github.com/repinger/ethold/internal/telegram"
)

var ErrAutoPresenceDisabled = errors.New("auto-presence is disabled")
var ErrNotLeader = errors.New("instance is not leader")

type ScannerStatus struct {
	StartTime        time.Time
	LastScanTime     time.Time
	LastScanDuration time.Duration
	LastScanErr      error
	LastAttended     int
	ScanPlan         ethol.ScanPlan
	TotalAttended    int
	TodayAttended    int
	Paused           bool
	WorkerCount      int
	MinDelay         time.Duration
	MaxDelay         time.Duration
	MinStagger       time.Duration
	MaxStagger       time.Duration
	User             *ethol.UserInfo
	ActiveCourse     string
	CourseCount      int
	Goroutines       int
	IsLeader         bool
}

type commandState struct {
	mu             sync.Mutex
	lastRelogin    time.Time
	lastRosterTime time.Time
	lastRosterMsg  string
}

type Scanner struct {
	auth         *ethol.AuthManager
	courses      *ethol.CourseManager
	presence     *ethol.PresenceEngine
	academic     *ethol.AcademicManager
	state        *StateManager
	notifier     *telegram.Notifier
	concurr      int
	lastMode     string
	startTime    time.Time
	scanMu       sync.Mutex
	queueBuf     []ethol.Course
	statusMu     sync.RWMutex
	lastScanTime time.Time
	lastScanDur  time.Duration
	lastScanErr  error
	lastAttended int
	currentPlan  ethol.ScanPlan
	paused       atomic.Bool
	minDelay     time.Duration
	maxDelay     time.Duration
	delayMu      sync.RWMutex
	minStagger   time.Duration
	maxStagger   time.Duration
	staggerMu    sync.RWMutex
	cmdState     commandState
	serverDown   atomic.Bool
	authFailed   atomic.Bool
	authReady    <-chan struct{}
	startupMsgID atomic.Int64
	wakeChan     chan struct{}
	leaderMu     sync.RWMutex
	leaderGate   func() bool
	haMu         sync.RWMutex
	haProvider   func() *telegram.HAStartupInfo
}

func NewScanner(
	auth *ethol.AuthManager,
	courses *ethol.CourseManager,
	presence *ethol.PresenceEngine,
	academic *ethol.AcademicManager,
	state *StateManager,
	notifier *telegram.Notifier,
	concurrency int,
) *Scanner {
	if concurrency <= 0 {
		concurrency = 4
	}
	return &Scanner{
		auth:       auth,
		courses:    courses,
		presence:   presence,
		academic:   academic,
		state:      state,
		notifier:   notifier,
		concurr:    concurrency,
		startTime:  time.Now(),
		minDelay:   2 * time.Second,
		maxDelay:   10 * time.Second,
		minStagger: 50 * time.Millisecond,
		maxStagger: 250 * time.Millisecond,
		wakeChan:   make(chan struct{}, 1),
	}
}

// Wake signals the scanner run loop to interrupt its wait timer immediately.
func (s *Scanner) Wake() {
	select {
	case s.wakeChan <- struct{}{}:
	default:
	}
}

// SetPaused toggles the paused state and wakes the run loop if resuming.
func (s *Scanner) SetPaused(paused bool) {
	s.paused.Store(paused)
	if !paused {
		s.Wake()
	}
}

// SetLeaderGate sets a predicate function to check leadership status.
func (s *Scanner) SetLeaderGate(gate func() bool) {
	s.leaderMu.Lock()
	defer s.leaderMu.Unlock()
	s.leaderGate = gate
}

// SetHAStatusProvider configures a provider function that returns HA runtime status.
func (s *Scanner) SetHAStatusProvider(provider func() *telegram.HAStartupInfo) {
	s.haMu.Lock()
	defer s.haMu.Unlock()
	s.haProvider = provider
}

// HAStatus returns the current HA status from the configured provider, if any.
func (s *Scanner) HAStatus() *telegram.HAStartupInfo {
	s.haMu.RLock()
	provider := s.haProvider
	s.haMu.RUnlock()
	if provider != nil {
		return provider()
	}
	return nil
}

func (s *Scanner) isLeader() bool {
	s.leaderMu.RLock()
	gate := s.leaderGate
	s.leaderMu.RUnlock()
	if gate == nil {
		return true
	}
	return gate()
}

func (s *Scanner) SetAuthReady(ready <-chan struct{}) {
	s.authReady = ready
}

func (s *Scanner) isAuthReady() bool {
	if s.authReady == nil {
		return true
	}
	select {
	case <-s.authReady:
		return true
	default:
		return false
	}
}

func (s *Scanner) waitAuthReady(ctx context.Context) error {
	if s.authReady == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.authReady:
		return nil
	}
}

func (s *Scanner) Status() ScannerStatus {
	s.statusMu.RLock()
	lastScanTime := s.lastScanTime
	lastScanDur := s.lastScanDur
	lastScanErr := s.lastScanErr
	lastAttended := s.lastAttended
	plan := s.currentPlan
	s.statusMu.RUnlock()

	if plan.Interval == 0 {
		plan = ethol.NextScanPlan(ethol.NowWIB(), nil)
	}

	minD, maxD := s.PresenceDelay()
	minS, maxS := s.WorkerStagger()

	totalAttended := 0
	todayAttended := 0
	if s.state != nil {
		totalAttended = s.state.Count()
		todayAttended = s.state.CountWithPrefix(ethol.TodayDate(ethol.NowWIB()))
	}

	var user *ethol.UserInfo
	if s.auth != nil {
		user = s.auth.User()
	}

	courseCount := 0
	activeCourse := "Tidak ada"
	if s.courses != nil {
		courseCount = s.courses.CachedCount()
		if s.academic != nil {
			if y, sem, ok := s.courses.CachedActivePeriod(); ok {
				cachedCourses := s.courses.CachedCourses()
				if active := s.academic.CachedActiveCourse(ethol.NowWIB(), y, sem, cachedCourses); active != nil {
					activeCourse = active.CourseName()
				}
			}
		}
	}

	return ScannerStatus{
		StartTime:        s.startTime,
		LastScanTime:     lastScanTime,
		LastScanDuration: lastScanDur,
		LastScanErr:      lastScanErr,
		LastAttended:     lastAttended,
		ScanPlan:         plan,
		TotalAttended:    totalAttended,
		TodayAttended:    todayAttended,
		Paused:           s.paused.Load(),
		WorkerCount:      s.concurr,
		MinDelay:         minD,
		MaxDelay:         maxD,
		MinStagger:       minS,
		MaxStagger:       maxS,
		User:             user,
		ActiveCourse:     activeCourse,
		CourseCount:      courseCount,
		Goroutines:       runtime.NumGoroutine(),
		IsLeader:         s.isLeader(),
	}
}

func (s *Scanner) NotifyStarting(ctx context.Context, version string) error {
	if s.notifier == nil {
		return nil
	}
	status := s.Status()
	msgID, err := s.notifier.NotifyStarting(ctx, telegram.StartupInfo{
		Version:      version,
		AutoPresence: s.presence != nil,
		WorkerCount:  status.WorkerCount,
	})
	if err == nil && msgID > 0 {
		s.startupMsgID.Store(msgID)
	}
	return err
}

func (s *Scanner) NotifyStartup(ctx context.Context, version string) error {
	if s.notifier == nil {
		return nil
	}
	status := s.Status()
	var user *telegram.StartupUser
	if status.User != nil {
		user = &telegram.StartupUser{
			Nama:   status.User.Nama,
			NipNrp: status.User.NipNrp,
		}
	}
	haInfo := s.HAStatus()
	if haInfo == nil {
		haInfo = &telegram.HAStartupInfo{Enabled: false}
	}
	return s.notifier.NotifyStartup(ctx, telegram.StartupInfo{
		Version:       version,
		User:          user,
		AutoPresence:  s.presence != nil,
		WorkerCount:   status.WorkerCount,
		TotalRecords:  status.TotalAttended,
		TodayRecords:  status.TodayAttended,
		ScanInterval:  status.ScanPlan.Interval,
		InScanWindow:  status.ScanPlan.InWindow,
		EditMessageID: s.startupMsgID.Load(),
		HA:            haInfo,
	})
}

func (s *Scanner) PresenceDelay() (time.Duration, time.Duration) {
	s.delayMu.RLock()
	defer s.delayMu.RUnlock()
	return s.minDelay, s.maxDelay
}

func (s *Scanner) calculateDelay() time.Duration {
	s.delayMu.RLock()
	minD, maxD := s.minDelay, s.maxDelay
	s.delayMu.RUnlock()

	if maxD <= 0 {
		return 0
	}
	if maxD <= minD {
		return minD
	}
	diff := maxD - minD
	// ponytail: uniform random jitter; upgrade to configurable distribution if required.
	return minD + time.Duration(rand.Int64N(int64(diff)+1))
}

func (s *Scanner) WorkerStagger() (time.Duration, time.Duration) {
	s.staggerMu.RLock()
	defer s.staggerMu.RUnlock()
	return s.minStagger, s.maxStagger
}

func (s *Scanner) calculateWorkerStagger() time.Duration {
	s.staggerMu.RLock()
	minD, maxD := s.minStagger, s.maxStagger
	s.staggerMu.RUnlock()

	if maxD <= 0 {
		return 0
	}
	if maxD <= minD {
		return minD
	}
	diff := maxD - minD
	// ponytail: uniform random jitter; upgrade to configurable distribution if required.
	return minD + time.Duration(rand.Int64N(int64(diff)+1))
}

func (s *Scanner) calculateScanInterval(base time.Duration) time.Duration {
	return ethol.CalculateJitter(base, 0.15)
}

func prepareCourseQueue(dst []ethol.Course, courses []ethol.Course, activeNomor int) []ethol.Course {
	if cap(dst) >= len(courses) {
		dst = dst[:len(courses)]
	} else {
		dst = make([]ethol.Course, len(courses))
	}
	copy(dst, courses)
	if len(dst) <= 1 {
		return dst
	}

	startIdx := 0
	if activeNomor > 0 {
		for i, c := range dst {
			if c.Nomor == activeNomor {
				if i > 0 {
					activeCourse := dst[i]
					copy(dst[1:i+1], dst[0:i])
					dst[0] = activeCourse
				}
				startIdx = 1
				break
			}
		}
	}

	// ponytail: uniform shuffle for remaining courses; preserves active course priority at index 0.
	toShuffle := dst[startIdx:]
	rand.Shuffle(len(toShuffle), func(i, j int) {
		toShuffle[i], toShuffle[j] = toShuffle[j], toShuffle[i]
	})

	return dst
}

func (s *Scanner) ScanOnce(ctx context.Context) (int, error) {
	return s.ScanCourses(ctx, nil)
}

func (s *Scanner) TryScanOnce(ctx context.Context) (int, bool, error) {
	return s.TryScanCourses(ctx, nil)
}

func (s *Scanner) TryScanCourses(ctx context.Context, targetCourses []ethol.Course) (int, bool, error) {
	if s.presence == nil {
		return 0, false, ErrAutoPresenceDisabled
	}
	if !s.isLeader() {
		return 0, false, ErrNotLeader
	}
	if !s.isAuthReady() {
		return 0, false, errors.New("menunggu koneksi ke CAS SSO")
	}

	if !s.scanMu.TryLock() {
		return 0, true, nil
	}
	defer s.scanMu.Unlock()

	scanStart := time.Now()
	attended, err := s.scanCoursesInternal(ctx, targetCourses)
	scanDur := time.Since(scanStart)

	s.statusMu.Lock()
	s.lastScanTime = scanStart
	s.lastScanDur = scanDur
	s.lastScanErr = err
	s.lastAttended = attended
	s.statusMu.Unlock()

	return attended, false, err
}

func (s *Scanner) ScanCourses(ctx context.Context, targetCourses []ethol.Course) (int, error) {
	if s.presence == nil {
		return 0, ErrAutoPresenceDisabled
	}
	if !s.isLeader() {
		return 0, ErrNotLeader
	}
	if err := s.waitAuthReady(ctx); err != nil {
		return 0, err
	}

	s.scanMu.Lock()
	defer s.scanMu.Unlock()

	scanStart := time.Now()
	attended, err := s.scanCoursesInternal(ctx, targetCourses)
	scanDur := time.Since(scanStart)

	s.statusMu.Lock()
	s.lastScanTime = scanStart
	s.lastScanDur = scanDur
	s.lastScanErr = err
	s.lastAttended = attended
	s.statusMu.Unlock()

	return attended, err
}

type courseCheckResult struct {
	course ethol.Course
	key    string
	open   bool
	err    error
}

func (s *Scanner) ensureSessionFunc() func(context.Context) error {
	if s.auth == nil {
		return nil
	}
	return s.auth.EnsureSession
}

func (s *Scanner) loadCoursesForScan(ctx context.Context, targetCourses []ethol.Course) ([]ethol.Course, error) {
	if err := s.auth.EnsureSession(ctx); err != nil {
		return nil, fmt.Errorf("ensure session: %w", err)
	}
	if len(targetCourses) > 0 {
		return targetCourses, nil
	}
	courses, err := ethol.RetryUnauthorized(ctx, s.ensureSessionFunc(), func() ([]ethol.Course, error) {
		return s.courses.GetCourses(ctx)
	})
	if err != nil {
		return nil, fmt.Errorf("get courses: %w", err)
	}
	return courses, nil
}

func (s *Scanner) probeCourses(ctx context.Context, courseQueue []ethol.Course) ([]courseCheckResult, error) {
	jobs := make(chan ethol.Course, len(courseQueue))
	results := make(chan courseCheckResult, len(courseQueue))

	var wg sync.WaitGroup
	workers := s.concurr
	if workers > len(courseQueue) {
		workers = len(courseQueue)
	}
	devLog("Dispatching scan workers", "courses", len(courseQueue), "workers", workers)

	refresh := s.ensureSessionFunc()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				if stagger := s.calculateWorkerStagger(); stagger > 0 {
					timer := time.NewTimer(stagger)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
				type checkOut struct {
					key  string
					open bool
				}
				out, err := ethol.RetryUnauthorized(ctx, refresh, func() (checkOut, error) {
					key, open, cErr := s.presence.CheckCourse(ctx, c)
					return checkOut{key: key, open: open}, cErr
				})
				results <- courseCheckResult{course: c, key: out.key, open: out.open, err: err}
			}
		}()
	}

	for _, c := range courseQueue {
		jobs <- c
	}
	close(jobs)

	wg.Wait()
	close(results)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	collected := make([]courseCheckResult, 0, len(results))
	for res := range results {
		collected = append(collected, res)
	}
	return collected, nil
}

func (s *Scanner) processOpenPresences(ctx context.Context, results []courseCheckResult, totalCourses int) (int, error) {
	attendedCount := 0
	failedChecks := 0
	var firstCheckErr error
	refresh := s.ensureSessionFunc()

	for _, res := range results {
		if res.err != nil {
			failedChecks++
			if firstCheckErr == nil {
				firstCheckErr = res.err
			}
			slog.Warn("Failed checking course presence", "course", res.course.CourseName(), "error", res.err)
			continue
		}
		if !res.open || res.key == "" {
			continue
		}

		todayStr := ethol.TodayDate(ethol.NowWIB())
		todayKey := todayStr + "_" + res.key
		if s.state.Has(res.key) || s.state.Has(todayKey) {
			slog.Debug("Active presence already recorded", "course", res.course.CourseName(), "key", res.key)
			continue
		}

		slog.Info("Open presence discovered!", "course", res.course.CourseName(), "key", res.key)

		if delay := s.calculateDelay(); delay > 0 {
			slog.Info("Delaying presence submission...", "course", res.course.CourseName(), "delay", delay)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return attendedCount, ctx.Err()
			case <-timer.C:
			}
		}

		if !s.isLeader() {
			return attendedCount, ErrNotLeader
		}

		submitNow := ethol.NowWIB()
		todayStr = ethol.TodayDate(submitNow)
		todayKey = todayStr + "_" + res.key
		if s.state.Has(res.key) || s.state.Has(todayKey) {
			slog.Debug("Active presence already recorded", "course", res.course.CourseName(), "key", res.key)
			continue
		}

		type submitOut struct {
			msg       string
			isSuccess bool
		}
		out, submitErr := ethol.RetryUnauthorized(ctx, refresh, func() (submitOut, error) {
			studentID := 0
			if user := s.auth.User(); user != nil {
				studentID = user.Nomor
			}
			msg, ok, err := s.presence.Submit(ctx, res.course, res.key, studentID)
			return submitOut{msg: msg, isSuccess: ok}, err
		})
		if submitErr != nil {
			slog.Error("Failed to submit presence", "course", res.course.CourseName(), "error", submitErr)
			continue
		}

		if !out.isSuccess {
			slog.Warn("Presence response status not recognized as success", "course", res.course.CourseName(), "msg", out.msg)
			continue
		}

		slog.Info("Presence recorded successfully", "course", res.course.CourseName(), "msg", out.msg)
		timeStr := submitNow.Format("15:04")
		rec := PresenceRecord{
			Key:        todayKey,
			CourseName: res.course.CourseName(),
			Dosen:      res.course.Dosen,
			Time:       timeStr,
		}
		rawRec := PresenceRecord{
			Key:        res.key,
			CourseName: res.course.CourseName(),
			Dosen:      res.course.Dosen,
			Time:       timeStr,
		}
		if err := s.state.AddRecord(rawRec, rec); err != nil {
			slog.Error("Failed to persist presence state", "course", res.course.CourseName(), "key", res.key, "error", err)
		}
		if s.academic != nil {
			s.academic.InvalidateAttendanceCache()
		}
		respText := out.msg
		if s.academic != nil {
			if attendees, _, total, rErr := s.academic.GetAttendanceRoster(ctx, res.course, res.key); rErr == nil && len(attendees) > 0 {
				if total > 0 {
					respText = fmt.Sprintf("%s (%d/%d hadir)", out.msg, len(attendees), total)
				} else {
					respText = fmt.Sprintf("%s (%d hadir)", out.msg, len(attendees))
				}
			}
		}
		if s.notifier != nil {
			_ = s.notifier.NotifyPresenceSuccess(ctx, res.course.CourseName(), res.course.Dosen, res.key, respText)
		}
		attendedCount++
	}

	if attendedCount == 0 && failedChecks == totalCourses {
		return 0, fmt.Errorf("all %d course presence checks failed: %w", failedChecks, firstCheckErr)
	}
	return attendedCount, nil
}

func (s *Scanner) scanCoursesInternal(ctx context.Context, targetCourses []ethol.Course) (int, error) {
	courses, err := s.loadCoursesForScan(ctx, targetCourses)
	if err != nil {
		return 0, err
	}
	if len(courses) == 0 {
		slog.Debug("No courses to scan")
		return 0, nil
	}

	activeNomor := 0
	if s.academic != nil {
		tahun, semester, _ := s.courses.ActivePeriod(ctx)
		if active := s.academic.GetActiveCourse(ctx, ethol.NowWIB(), tahun, semester, courses); active != nil {
			activeNomor = active.Nomor
		}
	}
	s.queueBuf = prepareCourseQueue(s.queueBuf, courses, activeNomor)

	results, err := s.probeCourses(ctx, s.queueBuf)
	if err != nil {
		return 0, err
	}

	attendedCount, err := s.processOpenPresences(ctx, results, len(s.queueBuf))
	if err != nil {
		return attendedCount, err
	}

	if s.academic != nil {
		s.academic.SweepExpired()
	}

	s.cmdState.mu.Lock()
	if !s.cmdState.lastRosterTime.IsZero() && time.Since(s.cmdState.lastRosterTime) >= 20*time.Second {
		s.cmdState.lastRosterMsg = ""
	}
	s.cmdState.mu.Unlock()

	return attendedCount, nil
}

func (s *Scanner) computeScanPlan(ctx context.Context, now time.Time) ethol.ScanPlan {
	if s.academic == nil || s.courses == nil {
		return ethol.NextScanPlan(now, nil)
	}

	refresh := s.ensureSessionFunc()
	type periodOut struct {
		tahun    int
		semester int
	}
	period, err := ethol.RetryUnauthorized(ctx, refresh, func() (periodOut, error) {
		t, sem, pErr := s.courses.ActivePeriod(ctx)
		return periodOut{tahun: t, semester: sem}, pErr
	})
	if err != nil {
		slog.Warn("Failed to get active period for scan plan", "error", err)
		return ethol.NextScanPlan(now, nil)
	}

	items, err := ethol.RetryUnauthorized(ctx, refresh, func() ([]ethol.ScheduleItem, error) {
		return s.academic.GetSchedule(ctx, period.tahun, period.semester)
	})
	if err != nil {
		slog.Warn("Failed to get schedule for scan plan, falling back to active interval", "error", err)
		return ethol.ScanPlan{
			Interval: ethol.ActiveInterval,
			Courses:  nil,
			InWindow: false,
		}
	}

	courses, err := ethol.RetryUnauthorized(ctx, refresh, func() ([]ethol.Course, error) {
		return s.courses.GetCourses(ctx)
	})
	if err != nil {
		slog.Warn("Failed to get courses for scan plan", "error", err)
		return ethol.NextScanPlan(now, nil)
	}

	windows := ethol.ComputeScanWindows(items, courses, now)
	return ethol.NextScanPlan(now, windows)
}

func (s *Scanner) Run(ctx context.Context) error {
	if s.presence == nil {
		slog.Info("Auto-presence daemon loop disabled")
		<-ctx.Done()
		return nil
	}

	if err := s.waitAuthReady(ctx); err != nil {
		return nil //nolint:nilerr // daemon shutdown via context cancellation returns nil
	}

	slog.Info("Starting auto-presence daemon loop")

	for {
		select {
		case <-ctx.Done():
			slog.Info("Auto-presence daemon loop stopped")
			return nil
		default:
		}

		isLeader := s.isLeader()
		paused := s.paused.Load()

		var waitInterval time.Duration
		if !isLeader || paused {
			if !isLeader {
				slog.Debug("Auto-presence scanner is in standby (not leader), skipping cycle")
			} else {
				slog.Debug("Auto-presence scanner is paused, skipping cycle")
			}
			waitInterval = s.calculateScanInterval(ethol.BackgroundInterval)
		} else {
			now := ethol.NowWIB()
			plan := s.computeScanPlan(ctx, now)

			s.statusMu.Lock()
			s.currentPlan = plan
			s.statusMu.Unlock()

			modeName := "BACKGROUND"
			if plan.InWindow {
				modeName = "AKTIF"
			}
			if modeName != s.lastMode {
				slog.Info("Operational mode changed", "mode", modeName, "interval", plan.Interval, "courses", len(plan.Courses))
				s.lastMode = modeName
			}
			devLog("Scan plan evaluated", "in_window", plan.InWindow, "interval", plan.Interval, "courses", len(plan.Courses))

			scanStart := time.Now()
			attended, err := s.ScanCourses(ctx, plan.Courses)
			if err != nil {
				slog.Error("Scan cycle error", "error", err)
				s.handleScanError(ctx, err)
			} else {
				s.handleScanSuccess(ctx)
				if attended > 0 {
					slog.Info("Scan cycle completed", "attended", attended, "duration", time.Since(scanStart))
				}
			}

			waitInterval = plan.Interval
			if plan.InWindow || plan.Interval >= ethol.BackgroundInterval {
				waitInterval = s.calculateScanInterval(plan.Interval)
			}
		}

		timer := time.NewTimer(waitInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		case <-s.wakeChan:
			timer.Stop()
		}
	}
}

func (s *Scanner) handleScanError(ctx context.Context, err error) {
	if s.notifier == nil || err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrNotLeader) || errors.Is(err, ErrAutoPresenceDisabled) || ctx.Err() != nil {
		return
	}
	if isAuthFailure(err) {
		if !s.authFailed.Swap(true) {
			_ = s.notifier.NotifyAuthFailure(ctx, err)
		}
		return
	}
	if !s.serverDown.Swap(true) {
		_ = s.notifier.NotifyServerError(ctx, err)
	}
}

func (s *Scanner) handleScanSuccess(ctx context.Context) {
	s.authFailed.Store(false)
	if s.serverDown.Swap(false) && s.notifier != nil {
		_ = s.notifier.NotifyServerRecovery(ctx)
	}
}

func isAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ethol.ErrUnauthorized) {
		return true
	}
	errStr := strings.ToLower(err.Error())
	return strings.Contains(errStr, "401") ||
		strings.Contains(errStr, "403") ||
		strings.Contains(errStr, "unauthorized") ||
		strings.Contains(errStr, "kredensial") ||
		strings.Contains(errStr, "token validation failed")
}
