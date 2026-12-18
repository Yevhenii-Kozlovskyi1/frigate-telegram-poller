package service

import (
	"testing"

	"frigate-telegram-poller/internal/domain"
)

func TestAttributeFilter(t *testing.T) {
	tests := []struct {
		name    string
		labels  []string
		cameras []string
		ev      domain.Event
		want    bool
	}{
		{"empty filters allow all", nil, nil, domain.Event{ID: "1", Label: "dog", Camera: "x"}, true},
		{"label match", []string{"person"}, nil, domain.Event{ID: "1", Label: "person"}, true},
		{"label mismatch", []string{"person"}, nil, domain.Event{ID: "1", Label: "dog"}, false},
		{"camera mismatch", nil, []string{"front"}, domain.Event{ID: "1", Camera: "back"}, false},
		{"both match", []string{"car"}, []string{"front"}, domain.Event{ID: "1", Label: "car", Camera: "front"}, true},
		{"missing id", nil, nil, domain.Event{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := NewAttributeFilter(tc.labels, tc.cameras).Allow(tc.ev)
			if got != tc.want {
				t.Fatalf("Allow() = %v (%s), want %v", got, reason, tc.want)
			}
		})
	}
}
