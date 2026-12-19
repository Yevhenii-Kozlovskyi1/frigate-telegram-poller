// Package frigate is the adapter that implements domain.EventSource
// on top of Frigate's HTTP API.
package frigate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"frigate-telegram-poller/internal/domain"
)

const (
	defaultPageSize = 100
	defaultMaxPages = 50
	maxBodyBytes    = 32 << 20
)

type Client struct {
	baseURL  string
	http     *http.Client
	pageSize int
	maxPages int
	log      *slog.Logger
}

func NewClient(baseURL string, httpClient *http.Client, log *slog.Logger) *Client {
	return &Client{
		baseURL:  strings.TrimRight(baseURL, "/"),
		http:     httpClient,
		pageSize: defaultPageSize,
		maxPages: defaultMaxPages,
		log:      log,
	}
}

var _ domain.EventSource = (*Client)(nil)

// ListEvents returns finished events in (after, before], oldest first,
// transparently following pagination.
func (c *Client) ListEvents(ctx context.Context, after, before time.Time) ([]domain.Event, error) {
	var all []domain.Event
	for page := 0; page < c.maxPages; page++ {
		events, rawCount, err := c.fetchPage(ctx, after, before, page*c.pageSize)
		if err != nil {
			return nil, err
		}
		all = append(all, events...)
		if rawCount < c.pageSize {
			return all, nil
		}
	}
	c.log.Warn("reached max pages while listing events; the rest is picked up next cycle",
		"max_pages", c.maxPages, "page_size", c.pageSize)
	return all, nil
}

func (c *Client) fetchPage(ctx context.Context, after, before time.Time, offset int) ([]domain.Event, int, error) {
	q := url.Values{}
	q.Set("after", formatEpoch(after))
	q.Set("before", formatEpoch(before))
	q.Set("limit", strconv.Itoa(c.pageSize))
	q.Set("offset", strconv.Itoa(offset))
	q.Set("in_progress", "0")
	q.Set("sort", "date_asc")
	endpoint := c.baseURL + "/api/events?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("frigate: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	start := time.Now()
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("frigate: request failed: %w", err)
	}
	defer resp.Body.Close()
	c.log.Debug("frigate response", "url", endpoint, "status", resp.StatusCode, "elapsed", time.Since(start), "offset", offset)

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, 0, fmt.Errorf("frigate: unexpected status %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}

	var raws []json.RawMessage
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&raws); err != nil {
		return nil, 0, fmt.Errorf("frigate: expected a JSON array from /api/events: %w", err)
	}

	events := make([]domain.Event, 0, len(raws))
	for _, raw := range raws {
		var dto eventDTO
		if err := json.Unmarshal(raw, &dto); err != nil {
			c.log.Warn("skipping undecodable event", "error", err)
			continue
		}
		ev := dto.toDomain()
		c.log.Debug("event", "id", ev.ID, "camera", ev.Camera, "label", ev.Label,
			"sub_label", ev.SubLabel, "start", ev.StartTime, "end", ev.EndTime)
		events = append(events, ev)
	}
	return events, len(raws), nil
}

func formatEpoch(t time.Time) string {
	return strconv.FormatFloat(domain.EpochSeconds(t), 'f', 3, 64)
}
