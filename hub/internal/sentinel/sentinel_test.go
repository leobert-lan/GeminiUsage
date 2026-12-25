package sentinel

import (
	"testing"
	"time"
)

func TestParseFeedXML_AtomAndResetSignal(t *testing.T) {
	atomXML := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>t3_abc123</id>
    <title>Santa is in town: Varun Mohan just announced a global Antigravity quota reset!</title>
    <link href="https://www.reddit.com/r/google_antigravity/comments/abc123" />
    <updated>2026-12-24T18:00:00+00:00</updated>
    <summary>Gemini quota reset for everyone without changing weekly schedules.</summary>
  </entry>
  <entry>
    <id>t3_xyz999</id>
    <title>When does my weekly quota reset?</title>
    <link href="https://www.reddit.com/r/google_antigravity/comments/xyz999" />
    <updated>2026-12-24T12:00:00+00:00</updated>
    <summary>Just asking how often limits refresh.</summary>
  </entry>
</feed>`)

	entries, err := ParseFeedXML(atomXML)
	if err != nil {
		t.Fatalf("ParseFeedXML failed: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if !IsResetSignal(entries[0].Title, entries[0].Summary) {
		t.Fatalf("expected entry 0 to trigger reset signal")
	}
	if IsResetSignal(entries[1].Title, entries[1].Summary) {
		t.Fatalf("expected question entry 1 NOT to trigger reset signal")
	}
}

func TestComputeHolidayAlert(t *testing.T) {
	if msg := ComputeHolidayAlert(time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)); msg == "" {
		t.Fatalf("expected Christmas holiday alert")
	}
	if msg := ComputeHolidayAlert(time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)); msg != "" {
		t.Fatalf("expected empty alert on regular July day, got %q", msg)
	}
}
