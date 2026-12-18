package service

import (
	"fmt"
	"sort"

	"frigate-telegram-poller/internal/domain"
)

// AttributeFilter allows events by label and camera. An empty set means "any".
type AttributeFilter struct {
	labels  map[string]struct{}
	cameras map[string]struct{}
}

var _ domain.Filter = (*AttributeFilter)(nil)

func NewAttributeFilter(labels, cameras []string) *AttributeFilter {
	return &AttributeFilter{labels: toSet(labels), cameras: toSet(cameras)}
}

func (f *AttributeFilter) Allow(ev domain.Event) (bool, string) {
	if ev.ID == "" {
		return false, "missing event id"
	}
	if len(f.labels) > 0 {
		if _, ok := f.labels[ev.Label]; !ok {
			return false, fmt.Sprintf("label %q not in allowed labels %v", ev.Label, keys(f.labels))
		}
	}
	if len(f.cameras) > 0 {
		if _, ok := f.cameras[ev.Camera]; !ok {
			return false, fmt.Sprintf("camera %q not in allowed cameras %v", ev.Camera, keys(f.cameras))
		}
	}
	return true, "matched filters"
}

func toSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}

func keys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
