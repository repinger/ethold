package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/repinger/ethold/internal/ethol"
)

func TestStateManager(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "attended_keys.json")

	if _, err := NewStateManager(statePath, 10, 20); err == nil {
		t.Fatal("expected error with multiple retentionDays, got nil")
	}

	sm, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("new state manager: %v", err)
	}

	if sm.Has("key1") {
		t.Fatal("expected key1 to be absent")
	}

	if err := sm.AddRecord(PresenceRecord{Key: "key1"}, PresenceRecord{Key: "key2"}); err != nil {
		t.Fatalf("add keys: %v", err)
	}

	if !sm.Has("key1") || !sm.Has("key2") {
		t.Fatal("expected key1 and key2 to be present")
	}
	if sm.Count() != 2 {
		t.Fatalf("expected count 2, got %d", sm.Count())
	}

	// Reload from disk
	sm2, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("reload state manager: %v", err)
	}
	if !sm2.Has("key1") || !sm2.Has("key2") {
		t.Fatal("persisted keys not found after reload")
	}

	today := ethol.TodayDate(ethol.NowWIB())
	yesterday := ethol.TodayDate(ethol.NowWIB().AddDate(0, 0, -1))
	k1, k2, k3 := today+"_abc", today+"_def", yesterday+"_xyz"
	if err := sm2.AddRecord(PresenceRecord{Key: k1}, PresenceRecord{Key: k2}, PresenceRecord{Key: k3}); err != nil {
		t.Fatalf("add prefixed keys: %v", err)
	}

	todayRecords := sm2.RecordsWithPrefix(today + "_")
	if len(todayRecords) != 2 {
		t.Fatalf("expected 2 records with prefix, got %d", len(todayRecords))
	}
	if todayRecords[0].Key != k1 || todayRecords[1].Key != k2 {
		t.Fatalf("unexpected records: %v", todayRecords)
	}
}

func TestStateManager_CreatesDirectory(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "nested", "sub", "attended_keys.json")

	sm, err := NewStateManager(nested)
	if err != nil {
		t.Fatalf("expected nested directory to be created: %v", err)
	}
	if err := sm.AddRecord(PresenceRecord{Key: "test-key"}); err != nil {
		t.Fatalf("failed to add key: %v", err)
	}
}

func TestStateManager_Records(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "attended_keys.json")

	sm, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("new state manager: %v", err)
	}

	today := ethol.TodayDate(ethol.NowWIB())
	key := today + "_key1"
	rec := PresenceRecord{
		Key:        key,
		CourseName: "Pemrograman Web",
		Dosen:      "Dr. Tech",
		Time:       "08:30",
	}

	if err := sm.AddRecord(rec); err != nil {
		t.Fatalf("add record: %v", err)
	}

	if !sm.Has(key) {
		t.Fatal("expected key to exist")
	}

	recs := sm.RecordsWithPrefix(today + "_")
	if len(recs) != 1 {
		t.Fatalf("expected 1 record, got %d", len(recs))
	}
	if recs[0].CourseName != "Pemrograman Web" || recs[0].Dosen != "Dr. Tech" {
		t.Fatalf("unexpected record details: %+v", recs[0])
	}

	// Reload and verify persistence
	sm2, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("reload state manager: %v", err)
	}
	recs2 := sm2.RecordsWithPrefix(today + "_")
	if len(recs2) != 1 || recs2[0].CourseName != "Pemrograman Web" {
		t.Fatalf("unexpected reloaded records: %+v", recs2)
	}
}

func TestStateManager_LegacyMigration(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "legacy.json")

	today := ethol.TodayDate(ethol.NowWIB())
	legacyKey := today + "_legacy"

	// Write old-style JSON without records field
	oldJSON := fmt.Sprintf(`{"attended_keys":["legacy-key",%q],"last_updated":"%sT00:00:00Z"}`, legacyKey, today)
	if err := os.WriteFile(statePath, []byte(oldJSON), 0644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}

	sm, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("load legacy state: %v", err)
	}

	if !sm.Has("legacy-key") || !sm.Has(legacyKey) {
		t.Fatal("expected legacy keys to exist")
	}

	recs := sm.RecordsWithPrefix(today + "_")
	if len(recs) != 1 {
		t.Fatalf("expected 1 legacy record, got %d", len(recs))
	}
	if recs[0].Key != legacyKey || recs[0].CourseName != "" {
		t.Fatalf("unexpected legacy record: %+v", recs[0])
	}
}

func TestStateManager_CountWithPrefix(t *testing.T) {
	sm := &StateManager{
		records: make(map[string]PresenceRecord),
	}
	sm.records["2026-09-11_a"] = PresenceRecord{Key: "2026-09-11_a"}
	sm.records["2026-09-11_b"] = PresenceRecord{Key: "2026-09-11_b"}
	sm.records["2026-09-10_c"] = PresenceRecord{Key: "2026-09-10_c"}

	if cnt := sm.CountWithPrefix("2026-09-11_"); cnt != 2 {
		t.Fatalf("expected 2, got %d", cnt)
	}
	if cnt := sm.CountWithPrefix("2026-09-12_"); cnt != 0 {
		t.Fatalf("expected 0, got %d", cnt)
	}
}

func TestStateManager_RetentionPruning(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "retention.json")

	// Set retention of 10 days
	sm, err := NewStateManager(statePath, 10)
	if err != nil {
		t.Fatalf("create state manager: %v", err)
	}

	oldDate := time.Now().AddDate(0, 0, -20).Format("2006-01-02")
	recentDate := time.Now().AddDate(0, 0, -2).Format("2006-01-02")

	oldKey := oldDate + "_oldkey"
	recentKey := recentDate + "_recentkey"

	if err := sm.AddRecord(
		PresenceRecord{Key: oldKey, CourseName: "Old Course", Date: oldDate},
		PresenceRecord{Key: recentKey, CourseName: "Recent Course", Date: recentDate},
		PresenceRecord{Key: "undated_key", CourseName: "Undated Course"},
	); err != nil {
		t.Fatalf("add records: %v", err)
	}

	// oldKey should be pruned during saveLocked because it's 20 days old (> 10 days retention)
	if sm.Has(oldKey) {
		t.Errorf("expected %s to be pruned", oldKey)
	}
	if !sm.Has(recentKey) {
		t.Errorf("expected %s to be kept", recentKey)
	}
	if !sm.Has("undated_key") {
		t.Error("expected undated_key to be kept")
	}

	// Reload state and verify persistence reflects pruning
	sm2, err := NewStateManager(statePath, 10)
	if err != nil {
		t.Fatalf("reload state: %v", err)
	}
	if sm2.Has(oldKey) {
		t.Errorf("expected reloaded state not to have %s", oldKey)
	}
	if !sm2.Has(recentKey) {
		t.Errorf("expected reloaded state to have %s", recentKey)
	}
}

func (sm *StateManager) pruneOlderThanForTest(cutoff time.Time) int {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.pruneLocked(cutoff)
}

func TestStateManager_DailyPruneDeduplication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	sm, err := NewStateManager(path, 30)
	if err != nil {
		t.Fatalf("NewStateManager failed: %v", err)
	}

	today := ethol.TodayDate(ethol.NowWIB())

	// First AddRecord should trigger prune and set lastPruneDate
	err = sm.AddRecord(PresenceRecord{Key: "today_rec", Date: today})
	if err != nil {
		t.Fatalf("AddRecord failed: %v", err)
	}
	if sm.lastPruneDate != today {
		t.Fatalf("expected lastPruneDate %q, got %q", today, sm.lastPruneDate)
	}

	// Subsequent AddRecord on same day should preserve lastPruneDate
	err = sm.AddRecord(PresenceRecord{Key: "today_rec_2", Date: today})
	if err != nil {
		t.Fatalf("AddRecord failed: %v", err)
	}
	if sm.lastPruneDate != today {
		t.Fatalf("expected lastPruneDate to remain %q, got %q", today, sm.lastPruneDate)
	}
}

func TestStateManager_PruneOlderThan(t *testing.T) {
	sm := &StateManager{
		records: make(map[string]PresenceRecord),
	}
	sm.records["2026-08-01_a"] = PresenceRecord{Key: "2026-08-01_a", Date: "2026-08-01"}
	sm.records["2026-09-01_b"] = PresenceRecord{Key: "2026-09-01_b", Date: "2026-09-01"}
	sm.records["undated"] = PresenceRecord{Key: "undated"}

	cutoff, _ := time.Parse("2006-01-02", "2026-08-15")
	pruned := sm.pruneOlderThanForTest(cutoff)

	if pruned != 1 {
		t.Fatalf("expected 1 pruned record, got %d", pruned)
	}
	if sm.Has("2026-08-01_a") {
		t.Error("expected 2026-08-01_a to be pruned")
	}
	if !sm.Has("2026-09-01_b") {
		t.Error("expected 2026-09-01_b to be kept")
	}
	if !sm.Has("undated") {
		t.Error("expected undated to be kept")
	}
}

func TestStateManager_PreservesDateWithoutMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	sm, err := NewStateManager(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Add record with only Key and Date (no CourseName, Dosen, or Time)
	oldDate := time.Now().AddDate(0, 0, -100).Format("2006-01-02")
	err = sm.AddRecord(PresenceRecord{
		Key:  "raw-token-999",
		Date: oldDate,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Reopen StateManager with 30-day retention
	sm2, err := NewStateManager(path, 30)
	if err != nil {
		t.Fatal(err)
	}

	// Because Date was preserved in disk state, it must be successfully pruned
	if sm2.Has("raw-token-999") {
		t.Error("expected raw-token-999 to be pruned after reload with retentionDays=30")
	}
}

func TestStateManager_AddRecord_UsesWIBDate(t *testing.T) {
	origLocal := time.Local
	defer func() { time.Local = origLocal }()
	time.Local = time.FixedZone("UTC-12", -12*3600)

	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	sm, err := NewStateManager(path, 0)
	if err != nil {
		t.Fatal(err)
	}

	err = sm.AddRecord(PresenceRecord{Key: "raw-session-key"})
	if err != nil {
		t.Fatal(err)
	}

	sm.mu.RLock()
	rec, ok := sm.records["raw-session-key"]
	sm.mu.RUnlock()
	if !ok {
		t.Fatal("record not found")
	}

	expectedDate := ethol.TodayDate(ethol.NowWIB())
	if rec.Date != expectedDate {
		t.Errorf("expected date %q (WIB), got %q", expectedDate, rec.Date)
	}
}

func TestStateManagerReloadAndHash(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state_reload.json")

	sm, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("new state manager: %v", err)
	}

	if sm.Hash() != 0 {
		t.Errorf("expected hash 0 for empty state, got %d", sm.Hash())
	}

	if err := sm.AddRecord(PresenceRecord{Key: "key_A"}, PresenceRecord{Key: "key_B"}); err != nil {
		t.Fatalf("add record: %v", err)
	}

	hash1 := sm.Hash()
	if hash1 == 0 {
		t.Fatalf("expected non-zero hash after adding records")
	}

	// Another manager pointing to same file
	sm2, err := NewStateManager(statePath)
	if err != nil {
		t.Fatalf("new sm2: %v", err)
	}
	if sm2.Hash() != hash1 {
		t.Errorf("expected sm2 hash %d to match sm1 hash %d", sm2.Hash(), hash1)
	}

	// Update sm by adding a key
	if err := sm.AddRecord(PresenceRecord{Key: "key_C"}); err != nil {
		t.Fatalf("add key_C: %v", err)
	}
	hash2 := sm.Hash()
	if hash2 == hash1 {
		t.Errorf("expected hash to change when key added")
	}

	// Before reload, sm2 doesn't have key_C
	if sm2.Has("key_C") {
		t.Errorf("sm2 should not have key_C before reload")
	}

	// After reload, sm2 gets key_C and matching hash
	if err := sm2.Reload(); err != nil {
		t.Fatalf("reload sm2: %v", err)
	}
	if !sm2.Has("key_C") {
		t.Errorf("sm2 should have key_C after reload")
	}
	if sm2.Hash() != hash2 {
		t.Errorf("expected sm2 hash %d to match sm hash %d after reload", sm2.Hash(), hash2)
	}
}

func BenchmarkStateManager_CountWithPrefix(b *testing.B) {
	sm := &StateManager{
		records: make(map[string]PresenceRecord),
	}
	for i := 0; i < 100; i++ {
		k := "2026-09-11_" + string(rune('A'+i))
		sm.records[k] = PresenceRecord{Key: k}
	}
	for i := 0; i < 50; i++ {
		k := "2026-09-10_" + string(rune('A'+i))
		sm.records[k] = PresenceRecord{Key: k}
	}
	b.ResetTimer()
	for b.Loop() {
		_ = sm.CountWithPrefix("2026-09-11_")
	}
}

func BenchmarkStateManager_AddRecord_1k(b *testing.B) {
	dir := b.TempDir()
	statePath := filepath.Join(dir, "bench_1k.json")
	sm, err := NewStateManager(statePath)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		sm.records[fmt.Sprintf("key_%04d", i)] = PresenceRecord{
			Key:        fmt.Sprintf("key_%04d", i),
			CourseName: "Pemrograman Web Lanjut",
			Dosen:      "Dr. Dosen Pengampu, S.Kom., M.T.",
			Time:       "08:00",
		}
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		_ = sm.AddRecord(PresenceRecord{
			Key:        fmt.Sprintf("bench_key_%d", i),
			CourseName: "Sistem Terdistribusi",
			Dosen:      "Dr. Lecturer",
			Time:       "10:00",
		})
	}
}

func BenchmarkStateManager_AddRecord_10k(b *testing.B) {
	dir := b.TempDir()
	statePath := filepath.Join(dir, "bench_10k.json")
	sm, err := NewStateManager(statePath)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 10000; i++ {
		sm.records[fmt.Sprintf("key_%05d", i)] = PresenceRecord{
			Key:        fmt.Sprintf("key_%05d", i),
			CourseName: "Pemrograman Web Lanjut",
			Dosen:      "Dr. Dosen Pengampu, S.Kom., M.T.",
			Time:       "08:00",
		}
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		_ = sm.AddRecord(PresenceRecord{
			Key:        fmt.Sprintf("bench_key_%d", i),
			CourseName: "Sistem Terdistribusi",
			Dosen:      "Dr. Lecturer",
			Time:       "10:00",
		})
	}
}

func BenchmarkStateManager_NewStateManager_10k(b *testing.B) {
	dir := b.TempDir()
	statePath := filepath.Join(dir, "bench_load_10k.json")
	sm, err := NewStateManager(statePath)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 10000; i++ {
		sm.records[fmt.Sprintf("key_%05d", i)] = PresenceRecord{
			Key:        fmt.Sprintf("key_%05d", i),
			CourseName: "Pemrograman Web Lanjut",
			Dosen:      "Dr. Dosen Pengampu, S.Kom., M.T.",
			Time:       "08:00",
		}
	}
	if err := sm.saveLocked(); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for b.Loop() {
		_, err := NewStateManager(statePath)
		if err != nil {
			b.Fatal(err)
		}
	}
}
