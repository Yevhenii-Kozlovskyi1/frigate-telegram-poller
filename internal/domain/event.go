// Package domain holds the core business types and the ports (interfaces)
// that the application layer depends on. It must not import any other
// package of this module, nor any third-party package.
package domain

import (
	"fmt"
	"math"
	"time"
)

// Event is a Frigate detection event, reduced to the fields this app needs.
type Event struct {
	ID            string
	Camera        string
	Label         string
	SubLabel      string
	Score         *float64
	SubLabelScore *float64
	HasClip       bool
	HasSnapshot   bool
	StartTime     time.Time // zero if unknown
	EndTime       time.Time // zero if unknown / still in progress
}

// Dimension is an event attribute that throttling can be keyed on.
type Dimension string

const (
	DimLabel    Dimension = "label"
	DimSubLabel Dimension = "sub_label"
	DimCamera   Dimension = "camera"
)

func ParseDimension(s string) (Dimension, error) {
	switch d := Dimension(s); d {
	case DimLabel, DimSubLabel, DimCamera:
		return d, nil
	}
	return "", fmt.Errorf("unknown dimension %q (want label, sub_label or camera)", s)
}

// Value returns the event's value for the given dimension.
func (e Event) Value(d Dimension) string {
	switch d {
	case DimLabel:
		return e.Label
	case DimSubLabel:
		return e.SubLabel
	case DimCamera:
		return e.Camera
	}
	return ""
}

// TimeFromEpoch converts fractional unix seconds (Frigate's format) to time.Time.
func TimeFromEpoch(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9)).UTC()
}

// EpochSeconds converts a time to fractional unix seconds.
func EpochSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}
