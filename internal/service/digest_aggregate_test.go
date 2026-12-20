package service

import (
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func f64(v float64) *float64 { return &v }

func TestBuildDigest_AggregatesByBucketLabelAndSubLabel(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := func(m, s int) time.Time { return base.Add(time.Duration(m)*time.Minute + time.Duration(s)*time.Second) }
	clip := func(ev domain.Event) string {
		if ev.HasClip {
			return "https://f/" + ev.ID
		}
		return ""
	}

	events := []domain.Event{
		{ID: "e1", Label: "person", SubLabel: "bob", Score: f64(0.5), HasClip: true, StartTime: at(2, 0)},
		{ID: "e2", Label: "person", SubLabel: "bob", Score: f64(0.9), HasClip: true, StartTime: at(7, 0)},
		{ID: "e3", Label: "person", SubLabel: "bob", Score: f64(0.6), HasClip: true, StartTime: at(8, 0)},
		{ID: "e4", Label: "person", StartTime: at(12, 0)},
		{ID: "e5", Label: "car", Score: f64(0.7), HasClip: true, StartTime: at(20, 0)}, // next bucket
	}
	d := buildDigest(base, base.Add(time.Hour), events, clip, 15*time.Minute, time.UTC)

	if d.Count != 5 || len(d.Buckets) != 2 {
		t.Fatalf("count=%d buckets=%d, want 5 and 2", d.Count, len(d.Buckets))
	}
	b := d.Buckets[0]
	if !b.From.Equal(base) || !b.To.Equal(base.Add(15*time.Minute)) || b.Count != 4 || len(b.Groups) != 2 {
		t.Fatalf("bucket 0 = %+v", b)
	}
	bob := b.Groups[0] // most frequent first
	if bob.SubLabel != "bob" || bob.Count != 3 || bob.TopScore == nil || *bob.TopScore != 0.9 {
		t.Fatalf("bob group = %+v", bob)
	}
	if bob.ClipURL != "https://f/e2" {
		t.Fatalf("clip should come from the best-scored event, got %q", bob.ClipURL)
	}
	anon := b.Groups[1]
	if anon.SubLabel != "" || anon.Count != 1 || anon.TopScore != nil || anon.ClipURL != "" {
		t.Fatalf("anonymous person group = %+v", anon)
	}

	b2 := d.Buckets[1]
	if !b2.From.Equal(base.Add(15*time.Minute)) || b2.Count != 1 || b2.Groups[0].Label != "car" {
		t.Fatalf("bucket 1 = %+v", b2)
	}
}

func TestBuildDigest_BucketsAlignToLocalClock(t *testing.T) {
	india := time.FixedZone("IST", 5*3600+30*60)
	// 10:02 UTC is 15:32 in IST, so the hourly bucket is 15:00-16:00 IST = 09:30-10:30 UTC.
	ev := domain.Event{ID: "e1", Label: "person", StartTime: time.Date(2026, 12, 18, 10, 2, 0, 0, time.UTC)}
	d := buildDigest(ev.StartTime, ev.StartTime.Add(time.Hour), []domain.Event{ev},
		func(domain.Event) string { return "" }, time.Hour, india)

	want := time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC)
	if len(d.Buckets) != 1 || !d.Buckets[0].From.Equal(want) {
		t.Fatalf("bucket start = %v, want %v", d.Buckets[0].From, want)
	}
}

func TestBuildDigest_Empty(t *testing.T) {
	now := time.Now()
	d := buildDigest(now, now.Add(time.Hour), nil, func(domain.Event) string { return "" }, time.Hour, time.UTC)
	if d.Count != 0 || len(d.Buckets) != 0 {
		t.Fatalf("digest = %+v", d)
	}
}
