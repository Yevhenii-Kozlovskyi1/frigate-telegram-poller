package frigate

import (
	"bytes"
	"encoding/json"

	"frigate-telegram-poller/internal/domain"
)

// eventDTO mirrors the subset of Frigate's /api/events payload we consume.
// It is deliberately private: the rest of the app only sees domain.Event,
// so Frigate API changes stay contained in this package.
type eventDTO struct {
	ID          string   `json:"id"`
	Camera      string   `json:"camera"`
	Label       string   `json:"label"`
	SubLabel    subLabel `json:"sub_label"`
	StartTime   *float64 `json:"start_time"`
	EndTime     *float64 `json:"end_time"`
	HasClip     bool     `json:"has_clip"`
	HasSnapshot bool     `json:"has_snapshot"`
	Data        struct {
		Score         *float64 `json:"score"`
		SubLabelScore *float64 `json:"sub_label_score"`
	} `json:"data"`
}

func (d eventDTO) toDomain() domain.Event {
	ev := domain.Event{
		ID:            d.ID,
		Camera:        d.Camera,
		Label:         d.Label,
		SubLabel:      string(d.SubLabel),
		Score:         d.Data.Score,
		SubLabelScore: d.Data.SubLabelScore,
		HasClip:       d.HasClip,
		HasSnapshot:   d.HasSnapshot,
	}
	if d.StartTime != nil {
		ev.StartTime = domain.TimeFromEpoch(*d.StartTime)
	}
	if d.EndTime != nil {
		ev.EndTime = domain.TimeFromEpoch(*d.EndTime)
	}
	return ev
}

// subLabel accepts null, a string, or Frigate's ["name", score] tuple form.
type subLabel string

func (s *subLabel) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*s = ""
		return nil
	}
	if b[0] == '[' {
		var tuple []json.RawMessage
		if err := json.Unmarshal(b, &tuple); err != nil {
			return err
		}
		if len(tuple) == 0 {
			*s = ""
			return nil
		}
		var name string
		if err := json.Unmarshal(tuple[0], &name); err != nil {
			return err
		}
		*s = subLabel(name)
		return nil
	}
	var name string
	if err := json.Unmarshal(b, &name); err != nil {
		return err
	}
	*s = subLabel(name)
	return nil
}
