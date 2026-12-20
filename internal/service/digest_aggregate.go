package service

import (
	"sort"
	"time"

	"frigate-telegram-poller/internal/domain"
)

type groupKey struct{ label, sub string }

type bucketAcc struct {
	from      time.Time
	groups    map[groupKey]*domain.DigestGroup
	clipScore map[groupKey]*float64 // score of the event whose clip is currently chosen
}

// buildDigest aggregates events into time buckets of the given size, aligned
// to loc's wall clock (so hourly buckets start on the hour even in zones with
// a 30/45-minute offset), and within each bucket by label and sub_label.
// Buckets without events are omitted.
func buildDigest(
	from, to time.Time,
	events []domain.Event,
	clipURL func(domain.Event) string,
	size time.Duration,
	loc *time.Location,
) domain.Digest {
	d := domain.Digest{From: from, To: to, Count: len(events)}

	accs := map[int64]*bucketAcc{}
	var starts []int64
	for _, ev := range events {
		at := ev.StartTime
		if at.IsZero() {
			at = from
		}
		bs := bucketStart(at, size, loc)
		acc, ok := accs[bs.Unix()]
		if !ok {
			acc = &bucketAcc{
				from:      bs,
				groups:    map[groupKey]*domain.DigestGroup{},
				clipScore: map[groupKey]*float64{},
			}
			accs[bs.Unix()] = acc
			starts = append(starts, bs.Unix())
		}
		acc.add(ev, clipURL(ev))
	}

	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })
	for _, s := range starts {
		d.Buckets = append(d.Buckets, accs[s].finish(size))
	}
	return d
}

// bucketStart returns the start of the bucket containing t, aligned to loc's clock.
func bucketStart(t time.Time, size time.Duration, loc *time.Location) time.Time {
	_, offset := t.In(loc).Zone()
	step := int64(size / time.Second)
	if step <= 0 {
		step = 1
	}
	local := t.Unix() + int64(offset)
	floor := local - ((local%step)+step)%step
	return time.Unix(floor-int64(offset), 0).UTC()
}

func (a *bucketAcc) add(ev domain.Event, clip string) {
	key := groupKey{label: ev.Label, sub: ev.SubLabel}
	g, ok := a.groups[key]
	if !ok {
		g = &domain.DigestGroup{Label: ev.Label, SubLabel: ev.SubLabel}
		a.groups[key] = g
	}
	g.Count++

	if ev.Score != nil && (g.TopScore == nil || *ev.Score > *g.TopScore) {
		v := *ev.Score
		g.TopScore = &v
	}

	// Prefer the clip of the best-scored event; unscored events only fill an empty slot.
	if clip != "" {
		cur := a.clipScore[key]
		better := g.ClipURL == "" || (ev.Score != nil && (cur == nil || *ev.Score > *cur))
		if better {
			g.ClipURL = clip
			if ev.Score != nil {
				v := *ev.Score
				a.clipScore[key] = &v
			}
		}
	}
}

func (a *bucketAcc) finish(size time.Duration) domain.DigestBucket {
	b := domain.DigestBucket{From: a.from, To: a.from.Add(size)}
	for _, g := range a.groups {
		b.Groups = append(b.Groups, *g)
		b.Count += g.Count
	}
	sort.Slice(b.Groups, func(i, j int) bool {
		x, y := b.Groups[i], b.Groups[j]
		if x.Count != y.Count {
			return x.Count > y.Count
		}
		if x.Label != y.Label {
			return x.Label < y.Label
		}
		return x.SubLabel < y.SubLabel
	})
	return b
}
