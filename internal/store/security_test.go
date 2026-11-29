package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSecurityEventsAndStats(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "sec_test.db"))
	if err != nil {
		t.Fatalf("failed to open store: %v", err)
	}
	defer db.Close()

	now := time.Now()
	ev1 := SecurityEventRecord{
		Timestamp:   now,
		SourceIP:    "1.2.3.4",
		CountryCode: "ID",
		AttackType:  "PANEL_BRUTE_FORCE",
		Severity:    "HIGH",
		Target:      "/api/auth/login",
		ActionTaken: "RATE_LIMITED",
		Details:     "Invalid password 5x",
	}
	id1, err := db.SaveSecurityEvent(ev1)
	if err != nil {
		t.Fatalf("SaveSecurityEvent failed: %v", err)
	}
	if id1 <= 0 {
		t.Fatalf("expected positive ID, got %d", id1)
	}

	ev2 := SecurityEventRecord{
		Timestamp:   now,
		SourceIP:    "5.6.7.8",
		CountryCode: "US",
		AttackType:  "HONEYPOT_PROBE",
		Severity:    "CRITICAL",
		Target:      "/.env",
		ActionTaken: "BLOCKED",
		Details:     "Scanner probe",
	}
	id2, err := db.SaveSecurityEvent(ev2)
	if err != nil {
		t.Fatalf("SaveSecurityEvent 2 failed: %v", err)
	}
	if id2 <= id1 {
		t.Fatalf("expected id2 > id1, got id2=%d id1=%d", id2, id1)
	}

	// Test List
	events, total, err := db.ListSecurityEvents(10, 0, "", "", "")
	if err != nil {
		t.Fatalf("ListSecurityEvents failed: %v", err)
	}
	if total != 2 || len(events) != 2 {
		t.Fatalf("expected 2 events, got total=%d len=%d", total, len(events))
	}
	if events[0].ID != id2 {
		t.Fatalf("expected newest event first, got ID=%d", events[0].ID)
	}
	if events[0].Timestamp.Hour() != now.Hour() {
		t.Fatalf("expected local hour %d preserved in Timestamp, got %d (%v)", now.Hour(), events[0].Timestamp.Hour(), events[0].Timestamp)
	}

	// Test Filter by attack type
	filtered, totalF, err := db.ListSecurityEvents(10, 0, "HONEYPOT_PROBE", "", "")
	if err != nil {
		t.Fatalf("ListSecurityEvents with filter failed: %v", err)
	}
	if totalF != 1 || len(filtered) != 1 || filtered[0].SourceIP != "5.6.7.8" {
		t.Fatalf("unexpected filtered events: %+v", filtered)
	}

	// Test Filter by search
	searchRes, totalS, err := db.ListSecurityEvents(10, 0, "", "", "1.2.3.4")
	if err != nil {
		t.Fatalf("ListSecurityEvents with search failed: %v", err)
	}
	if totalS != 1 || len(searchRes) != 1 || searchRes[0].SourceIP != "1.2.3.4" {
		t.Fatalf("unexpected search result: %+v", searchRes)
	}

	// Test Blocked IP
	exp := now.Add(1 * time.Hour)
	err = db.SaveBlockedIP(BlockedIPRecord{
		IP:        "5.6.7.8",
		Reason:    "Honeypot hit",
		BlockedAt: now,
		ExpiresAt: &exp,
	})
	if err != nil {
		t.Fatalf("SaveBlockedIP failed: %v", err)
	}

	blocked, rec, err := db.IsIPBlocked("5.6.7.8")
	if err != nil {
		t.Fatalf("IsIPBlocked failed: %v", err)
	}
	if !blocked || rec == nil || rec.Reason != "Honeypot hit" {
		t.Fatalf("expected 5.6.7.8 to be blocked, got %v (%+v)", blocked, rec)
	}

	blockedList, err := db.ListBlockedIPs()
	if err != nil {
		t.Fatalf("ListBlockedIPs failed: %v", err)
	}
	if len(blockedList) != 1 || blockedList[0].IP != "5.6.7.8" {
		t.Fatalf("unexpected blocked list: %+v", blockedList)
	}

	// Test Stats
	stats, err := db.GetSecurityStats()
	if err != nil {
		t.Fatalf("GetSecurityStats failed: %v", err)
	}
	if stats.TotalToday != 2 {
		t.Fatalf("expected TotalToday=2, got %d", stats.TotalToday)
	}
	if stats.Total7Days != 2 {
		t.Fatalf("expected Total7Days=2, got %d", stats.Total7Days)
	}
	if stats.TotalBlocked != 1 {
		t.Fatalf("expected TotalBlocked=1, got %d", stats.TotalBlocked)
	}
	if stats.CriticalCount != 1 {
		t.Fatalf("expected CriticalCount=1, got %d", stats.CriticalCount)
	}
	if stats.HighCount != 1 {
		t.Fatalf("expected HighCount=1, got %d", stats.HighCount)
	}

	// Test GeoIP Country Backfill
	_, err = db.SaveSecurityEvent(SecurityEventRecord{
		Timestamp:   now,
		SourceIP:    "9.9.9.9",
		CountryCode: "EXT",
		AttackType:  "PORT_SCAN",
		Severity:    "HIGH",
		Target:      "ports:22,80",
		ActionTaken: "LOGGED",
	})
	if err != nil {
		t.Fatalf("SaveSecurityEvent EXT failed: %v", err)
	}
	if err := db.UpdateSecurityEventCountry("9.9.9.9", "sg"); err != nil {
		t.Fatalf("UpdateSecurityEventCountry failed: %v", err)
	}
	backfilled, totalBF, err := db.ListSecurityEvents(10, 0, "", "", "9.9.9.9")
	if err != nil || totalBF != 1 || backfilled[0].CountryCode != "SG" {
		t.Fatalf("expected CountryCode=SG after backfill, got %+v (err=%v)", backfilled, err)
	}

	// Test Unblock
	if err := db.DeleteBlockedIP("5.6.7.8"); err != nil {
		t.Fatalf("DeleteBlockedIP failed: %v", err)
	}
	blocked, _, _ = db.IsIPBlocked("5.6.7.8")
	if blocked {
		t.Fatalf("expected 5.6.7.8 to be unblocked")
	}

	// Test Clear All Events
	if err := db.ClearAllSecurityEvents(); err != nil {
		t.Fatalf("ClearAllSecurityEvents failed: %v", err)
	}
	eventsAfter, totalAfter, _ := db.ListSecurityEvents(10, 0, "", "", "")
	if totalAfter != 0 || len(eventsAfter) != 0 {
		t.Fatalf("expected 0 events after clear, got %d", totalAfter)
	}
}

func TestPruneOldSecurityEvents(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "sec_prune.db"))
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer db.Close()

	now := time.Now()
	_, err = db.SaveSecurityEvent(SecurityEventRecord{
		Timestamp:   now.Add(-45 * 24 * time.Hour),
		SourceIP:    "203.0.113.10",
		CountryCode: "US",
		AttackType:  "SSH_BRUTE_FORCE",
		Severity:    "HIGH",
		Target:      "ssh:22",
		ActionTaken: "LOGGED",
	})
	if err != nil {
		t.Fatalf("save old event failed: %v", err)
	}
	_, err = db.SaveSecurityEvent(SecurityEventRecord{
		Timestamp:   now.Add(-2 * 24 * time.Hour),
		SourceIP:    "203.0.113.20",
		CountryCode: "SG",
		AttackType:  "WEB_SCANNER",
		Severity:    "HIGH",
		Target:      "/.env",
		ActionTaken: "BLOCKED",
	})
	if err != nil {
		t.Fatalf("save recent event failed: %v", err)
	}

	pruned, err := db.PruneOldSecurityEvents(30)
	if err != nil {
		t.Fatalf("PruneOldSecurityEvents failed: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 pruned event, got %d", pruned)
	}

	remaining, total, err := db.ListSecurityEvents(10, 0, "", "", "")
	if err != nil || total != 1 || len(remaining) != 1 || remaining[0].SourceIP != "203.0.113.20" {
		t.Fatalf("expected only 203.0.113.20 remaining after prune, got total=%d rows=%+v (err=%v)", total, remaining, err)
	}
}

func TestSecurityEventAndBlockTimezonePreservation(t *testing.T) {
	wib := time.FixedZone("WIB", 7*3600)
	prevLocal := time.Local
	time.Local = wib
	defer func() { time.Local = prevLocal }()

	db, err := New(filepath.Join(t.TempDir(), "sec_tz.db"))
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer db.Close()

	// Gunakan tanggal relatif terhadap waktu sekarang agar blok 24 jam tetap aktif saat dijalankan di tanggal berapa pun.
	tsWIB := time.Now().In(wib).Truncate(time.Second)
	if _, err := db.SaveSecurityEvent(SecurityEventRecord{
		Timestamp:   tsWIB,
		SourceIP:    "127.0.0.1",
		CountryCode: "LAN",
		AttackType:  "PANEL_BRUTE_FORCE",
		Severity:    "MEDIUM",
		Target:      "/api/auth/login",
		ActionTaken: "LOGGED",
	}); err != nil {
		t.Fatalf("save WIB event failed: %v", err)
	}

	wibRows, _, err := db.ListSecurityEvents(10, 0, "", "", "127.0.0.1")
	if err != nil || len(wibRows) != 1 {
		t.Fatalf("query WIB event failed: len=%d err=%v", len(wibRows), err)
	}
	if wibRows[0].Timestamp.Unix() != tsWIB.Unix() {
		t.Fatalf("security_events timezone drift! want %s (%d), got %s (%d)",
			tsWIB.Format(time.RFC3339), tsWIB.Unix(),
			wibRows[0].Timestamp.Format(time.RFC3339), wibRows[0].Timestamp.Unix())
	}

	expWIB := tsWIB.Add(24 * time.Hour)
	if err := db.SaveBlockedIP(BlockedIPRecord{
		IP:        "203.0.113.10",
		Reason:    "Test TZ",
		BlockedAt: tsWIB,
		ExpiresAt: &expWIB,
	}); err != nil {
		t.Fatalf("SaveBlockedIP failed: %v", err)
	}
	if err := db.SaveBlockedIP(BlockedIPRecord{
		IP:        "203.0.113.11",
		Reason:    "Test TZ Permanent",
		BlockedAt: tsWIB,
		ExpiresAt: nil,
	}); err != nil {
		t.Fatalf("SaveBlockedIP permanent failed: %v", err)
	}
	blkRows, err := db.ListBlockedIPs()
	if err != nil || len(blkRows) != 2 {
		t.Fatalf("ListBlockedIPs failed: len=%d err=%v", len(blkRows), err)
	}
	for _, b := range blkRows {
		if b.BlockedAt.Unix() != tsWIB.Unix() {
			t.Fatalf("blocked_ips timezone drift for %s! want %s (%d), got %s (%d)",
				b.IP, tsWIB.Format(time.RFC3339), tsWIB.Unix(),
				b.BlockedAt.Format(time.RFC3339), b.BlockedAt.Unix())
		}
		if b.IP == "203.0.113.10" && (b.ExpiresAt == nil || b.ExpiresAt.Unix() != expWIB.Unix()) {
			t.Fatalf("blocked_ips expires_at timezone drift! want %v, got %v", expWIB, b.ExpiresAt)
		}
		if b.IP == "203.0.113.11" && b.ExpiresAt != nil {
			t.Fatalf("expected nil ExpiresAt for permanent ban, got %v", b.ExpiresAt)
		}
	}
	blocked, rec, err := db.IsIPBlocked("203.0.113.10")
	if err != nil || !blocked || rec == nil || rec.BlockedAt.Unix() != tsWIB.Unix() {
		t.Fatalf("IsIPBlocked timezone check failed: blocked=%v rec=%+v err=%v", blocked, rec, err)
	}
}

func TestCleanExpiredBlockedIPsReturning(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "sec_exp.db"))
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer db.Close()

	now := time.Now()
	past := now.Add(-10 * time.Minute)
	future := now.Add(10 * time.Minute)

	if err := db.SaveBlockedIP(BlockedIPRecord{
		IP:        "198.51.100.1",
		Reason:    "Expired",
		BlockedAt: past.Add(-time.Hour),
		ExpiresAt: &past,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveBlockedIP(BlockedIPRecord{
		IP:        "198.51.100.2",
		Reason:    "Active",
		BlockedAt: now,
		ExpiresAt: &future,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveBlockedIP(BlockedIPRecord{
		IP:        "198.51.100.3",
		Reason:    "Permanent",
		BlockedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	expired, err := db.CleanExpiredBlockedIPsReturning()
	if err != nil {
		t.Fatalf("CleanExpiredBlockedIPsReturning failed: %v", err)
	}
	if len(expired) != 1 || expired[0] != "198.51.100.1" {
		t.Fatalf("expected [198.51.100.1] expired, got %v", expired)
	}

	active, err := db.ListBlockedIPs()
	if err != nil {
		t.Fatalf("ListBlockedIPs failed: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("expected 2 remaining active/permanent blocks, got %d", len(active))
	}
}
