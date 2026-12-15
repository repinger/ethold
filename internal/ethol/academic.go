package ethol

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cacheEntry[T any] struct {
	items     T
	timestamp time.Time
}

type (
	scheduleCacheEntry     = cacheEntry[[]ScheduleItem]
	taskCacheEntry         = cacheEntry[[]TaskItem]
	materialCacheEntry     = cacheEntry[[]MaterialItem]
	videoCacheEntry        = cacheEntry[[]VideoItem]
	attendanceCacheEntry   = cacheEntry[*AttendanceStats]
	examCacheEntry         = cacheEntry[[]ExamItem]
	announcementCacheEntry = cacheEntry[[]AnnouncementItem]
)

type AcademicManager struct {
	mu                    sync.RWMutex
	client                *http.Client
	baseURL               string
	ttl                   time.Duration
	scheduleCache         map[string]scheduleCacheEntry   // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	taskCache             map[int]taskCacheEntry          // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	materialCache         map[int]materialCacheEntry      // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	videoCache            map[int]videoCacheEntry         // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	attendanceCache       map[string]attendanceCacheEntry // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	examCache             map[string]examCacheEntry       // ponytail: in-memory map with TTL sufficient for single-user daemon; upgrade to bounded LRU if multi-tenant
	announcementCache     announcementCacheEntry
	processedNotifIDs     map[string]struct{} // ponytail: in-memory set bounded to maxNotifHistory; upgrade to persistent cache if multi-instance
	processedNotifQueue   []string
	notifHead             int
	processedNotifContent map[string]time.Time
	notifBaselineDone     bool
	timeNow               func() time.Time
}

const (
	maxNotifHistory        = 1000
	maxAcademicConcurrency = 6
	notifDedupWindow       = 24 * time.Hour
)

func NewAcademicManager(client *http.Client, baseURL string, ttl time.Duration) *AcademicManager {
	if client == nil {
		client = http.DefaultClient
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &AcademicManager{
		client:                client,
		baseURL:               strings.TrimRight(baseURL, "/"),
		ttl:                   ttl,
		timeNow:               time.Now,
		scheduleCache:         make(map[string]scheduleCacheEntry),
		taskCache:             make(map[int]taskCacheEntry),
		materialCache:         make(map[int]materialCacheEntry),
		videoCache:            make(map[int]videoCacheEntry),
		attendanceCache:       make(map[string]attendanceCacheEntry),
		examCache:             make(map[string]examCacheEntry),
		processedNotifIDs:     make(map[string]struct{}),
		processedNotifContent: make(map[string]time.Time),
	}
}

func (am *AcademicManager) now() time.Time {
	if am.timeNow != nil {
		return am.timeNow()
	}
	return time.Now()
}

func runCourseFanOut[T any](ctx context.Context, courses []Course, fn func(context.Context, Course) (T, error)) ([]T, error) {
	results := make([]T, len(courses))
	if len(courses) == 0 {
		return results, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error

	sem := make(chan struct{}, maxAcademicConcurrency)
loop:
	for i, c := range courses {
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func(idx int, crs Course) {
			defer func() {
				<-sem
				wg.Done()
			}()
			val, err := fn(ctx, crs)
			if err != nil {
				errOnce.Do(func() {
					firstErr = err
					cancel()
				})
				return
			}
			results[idx] = val
		}(i, c)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func fetchCachedPerCourse[T any](
	ctx context.Context,
	am *AcademicManager,
	courses []Course,
	cache map[int]cacheEntry[[]T],
	fetch func(context.Context, Course) ([]T, error),
) ([][]T, error) {
	results := make([][]T, len(courses))
	if len(courses) == 0 {
		return results, nil
	}

	now := am.now()
	var missIdx []int
	am.mu.RLock()
	for i, c := range courses {
		if entry, cached := cache[c.Nomor]; cached && now.Sub(entry.timestamp) < am.ttl {
			results[i] = entry.items
		} else {
			missIdx = append(missIdx, i)
		}
	}
	am.mu.RUnlock()

	if len(missIdx) == 0 {
		return results, nil
	}

	misses := make([]Course, len(missIdx))
	for i, origIdx := range missIdx {
		misses[i] = courses[origIdx]
	}
	fetched, err := runCourseFanOut(ctx, misses, fetch)
	if err != nil {
		return nil, err
	}
	for i, origIdx := range missIdx {
		results[origIdx] = fetched[i]
	}
	return results, nil
}

func (am *AcademicManager) InvalidateAttendanceCache() {
	am.mu.Lock()
	defer am.mu.Unlock()
	clear(am.attendanceCache)
}

func (am *AcademicManager) SweepExpired() {
	now := am.now()
	am.mu.Lock()
	defer am.mu.Unlock()
	am.sweepExpiredLocked(now)
}

func sweepMap[K comparable, V any](m map[K]cacheEntry[V], ttl time.Duration, now time.Time) {
	for k, e := range m {
		if now.Sub(e.timestamp) >= ttl {
			delete(m, k)
		}
	}
}

func countValid[K comparable, V any](m map[K]cacheEntry[V], ttl time.Duration, now time.Time) int {
	n := 0
	for _, e := range m {
		if now.Sub(e.timestamp) < ttl {
			n++
		}
	}
	return n
}

func (am *AcademicManager) sweepExpiredLocked(now time.Time) {
	sweepMap(am.scheduleCache, am.ttl, now)
	sweepMap(am.taskCache, am.ttl, now)
	sweepMap(am.materialCache, am.ttl, now)
	sweepMap(am.videoCache, am.ttl, now)
	sweepMap(am.attendanceCache, am.ttl, now)
	sweepMap(am.examCache, am.ttl, now)
	if !am.announcementCache.timestamp.IsZero() && now.Sub(am.announcementCache.timestamp) >= am.ttl {
		am.announcementCache = announcementCacheEntry{}
	}
	for k, ts := range am.processedNotifContent {
		if now.Sub(ts) >= notifDedupWindow {
			delete(am.processedNotifContent, k)
		}
	}
}

type AcademicCacheStats struct {
	SchedulesCount     int
	TasksCount         int
	MaterialsCount     int
	VideosCount        int
	AttendanceCount    int
	ExamsCount         int
	AnnouncementsCount int
	ProcessedNotifs    int
}

func (am *AcademicManager) CacheStats() AcademicCacheStats {
	now := am.now()
	am.mu.RLock()
	defer am.mu.RUnlock()

	annCount := 0
	if !am.announcementCache.timestamp.IsZero() && now.Sub(am.announcementCache.timestamp) < am.ttl {
		annCount = len(am.announcementCache.items)
	}
	return AcademicCacheStats{
		SchedulesCount:     countValid(am.scheduleCache, am.ttl, now),
		TasksCount:         countValid(am.taskCache, am.ttl, now),
		MaterialsCount:     countValid(am.materialCache, am.ttl, now),
		VideosCount:        countValid(am.videoCache, am.ttl, now),
		AttendanceCount:    countValid(am.attendanceCache, am.ttl, now),
		ExamsCount:         countValid(am.examCache, am.ttl, now),
		AnnouncementsCount: annCount,
		ProcessedNotifs:    len(am.processedNotifIDs),
	}
}

func parseCount(v any) int {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case int:
		return val
	case float64:
		return int(val)
	case string:
		s := strings.TrimSpace(val)
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f)
		}
		return 0
	default:
		return 0
	}
}

func parseFloat(v any) float64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return val
	case int:
		return float64(val)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(val), 64)
		return f
	default:
		return 0
	}
}
