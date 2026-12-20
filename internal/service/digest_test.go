package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

type memJobs struct{ m map[string]time.Time }

func (j *memJobs) LastRun(_ context.Context, job string) (time.Time, error) {
	t, ok := j.m[job]
	if !ok {
		return time.Time{}, domain.ErrNotFound
	}
	return t, nil
}

func (j *memJobs) SetLastRun(_ context.Context, job string, t time.Time) error {
	j.m[job] = t
	return nil
}

type fakePublisher struct {
	got  []domain.Digest
	fail bool
}

func (f *fakePublisher) PublishDigest(_ context.Context, d domain.Digest) error {
	if f.fail {
		return errors.New("telegram down")
	}
	f.got = append(f.got, d)
	return nil
}

func newDigestJob(events domain.EventStore, pub *fakePublisher, skipEmpty bool) (*DigestJob, *memJobs) {
	jobs := &memJobs{m: map[string]time.Time{}}
	j := NewDigestJob(events, jobs, pub,
		DigestOptions{Interval: time.Hour, ClipBaseURL: "https://frigate.example.com/", SkipEmpty: skipEmpty,
			BucketSize: 15 * time.Minute, Location: time.UTC},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.now = func() time.Time { return testNow }
	return j, jobs
}

func TestDigestJob_PublishesTableForThePeriod(t *testing.T) {
	ctx := context.Background()
	events := newMemEvents()
	pub := &fakePublisher{}
	j, jobs := newDigestJob(events, pub, true)

	j.loadLast(ctx) // first start: the window begins now
	if got := jobs.m[digestJobName]; !got.Equal(testNow) {
		t.Fatalf("first window should start now, got %v", got)
	}

	score := 0.87
	withClip := domain.Event{ID: "e1", Camera: "front", Label: "person", SubLabel: "bob", Score: &score,
		HasClip: true, StartTime: testNow.Add(10 * time.Minute), EndTime: testNow.Add(10*time.Minute + 8*time.Second)}
	noClip := domain.Event{ID: "e2", Camera: "back", Label: "car", StartTime: testNow.Add(20 * time.Minute)}
	outside := domain.Event{ID: "e3", Camera: "back", Label: "car", StartTime: testNow.Add(90 * time.Minute)}
	_ = events.Save(ctx, withClip, testNow.Add(10*time.Minute))
	_ = events.Save(ctx, noClip, testNow.Add(20*time.Minute))
	_ = events.Save(ctx, outside, testNow.Add(90*time.Minute)) // belongs to the next period

	j.now = func() time.Time { return testNow.Add(time.Hour + digestSafetyLag) }
	if err := j.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}

	if len(pub.got) != 1 || pub.got[0].Count != 2 || len(pub.got[0].Buckets) != 2 {
		t.Fatalf("digests = %+v", pub.got)
	}
	// testNow is 22:13:20Z: e1 (+10m) is in the 22:15 bucket, e2 (+20m) in the 22:30 bucket.
	first, second := pub.got[0].Buckets[0], pub.got[0].Buckets[1]
	g := first.Groups[0]
	if g.Label != "person" || g.SubLabel != "bob" || g.TopScore == nil || *g.TopScore != 0.87 {
		t.Fatalf("first group = %+v", g)
	}
	if want := "https://frigate.example.com/vod/event/e1/master.m3u8"; g.ClipURL != want {
		t.Fatalf("clip url = %q, want %q", g.ClipURL, want)
	}
	if second.Groups[0].ClipURL != "" {
		t.Fatalf("event without clip must have no URL: %q", second.Groups[0].ClipURL)
	}
	if want := testNow.Add(time.Hour); !jobs.m[digestJobName].Equal(want) {
		t.Fatalf("window end persisted = %v, want %v", jobs.m[digestJobName], want)
	}
}

func TestDigestJob_EmptyPeriod(t *testing.T) {
	ctx := context.Background()
	for _, skip := range []bool{true, false} {
		pub := &fakePublisher{}
		j, jobs := newDigestJob(newMemEvents(), pub, skip)
		j.loadLast(ctx)
		j.now = func() time.Time { return testNow.Add(time.Hour + digestSafetyLag) }

		if err := j.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if published := len(pub.got) == 1; published == skip {
			t.Fatalf("skipEmpty=%v but published=%v", skip, published)
		}
		if !jobs.m[digestJobName].Equal(testNow.Add(time.Hour)) {
			t.Fatalf("window should advance even when nothing is published (skipEmpty=%v)", skip)
		}
	}
}

func TestDigestJob_PublishFailureKeepsWindowOpen(t *testing.T) {
	ctx := context.Background()
	events := newMemEvents()
	pub := &fakePublisher{fail: true}
	j, jobs := newDigestJob(events, pub, true)
	j.loadLast(ctx)
	_ = events.Save(ctx, domain.Event{ID: "e1", Label: "person"}, testNow.Add(time.Minute))
	j.now = func() time.Time { return testNow.Add(time.Hour + digestSafetyLag) }

	if err := j.RunOnce(ctx); err == nil {
		t.Fatal("expected an error")
	}
	if !jobs.m[digestJobName].Equal(testNow) {
		t.Fatalf("window must not advance after a failed publish, got %v", jobs.m[digestJobName])
	}

	pub.fail = false // retry later: the same events plus the longer window
	j.now = func() time.Time { return testNow.Add(time.Hour + time.Minute) }
	if err := j.RunOnce(ctx); err != nil || len(pub.got) != 1 || pub.got[0].Count != 1 {
		t.Fatalf("retry: %+v %v", pub.got, err)
	}
}

func TestDigestJob_ResumesFromPersistedWindow(t *testing.T) {
	ctx := context.Background()
	j, jobs := newDigestJob(newMemEvents(), &fakePublisher{}, true)
	jobs.m[digestJobName] = testNow.Add(-3 * time.Hour)
	j.loadLast(ctx)
	if !j.last.Equal(testNow.Add(-3 * time.Hour)) {
		t.Fatalf("last = %v", j.last)
	}
}
