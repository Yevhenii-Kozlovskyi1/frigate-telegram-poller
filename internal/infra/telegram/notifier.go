// Package telegram is the adapter that implements domain.Notifier and
// domain.DigestPublisher using the Telegram Bot API.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"frigate-telegram-poller/internal/domain"
)

type Notifier struct {
	apiURL string
	token  string
	chatID string
	http   *http.Client
}

func New(apiURL, token, chatID string, httpClient *http.Client) *Notifier {
	return &Notifier{
		apiURL: strings.TrimRight(apiURL, "/"),
		token:  token,
		chatID: chatID,
		http:   httpClient,
	}
}

var (
	_ domain.Notifier        = (*Notifier)(nil)
	_ domain.DigestPublisher = (*Notifier)(nil)
)

type sendMessageRequest struct {
	ChatID    string `json:"chat_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode,omitempty"`
}

type apiResponse struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
}

// Notify sends a single event as plain text.
func (n *Notifier) Notify(ctx context.Context, ev domain.Event) error {
	return n.send(ctx, FormatMessage(ev), "")
}

// PublishDigest sends the digest table, split into several messages if it is
// too long for one. If a later part fails the whole digest is retried by the
// caller, so an earlier part can appear twice.
func (n *Notifier) PublishDigest(ctx context.Context, d domain.Digest) error {
	for i, msg := range FormatDigest(d) {
		if err := n.send(ctx, msg, "HTML"); err != nil {
			return fmt.Errorf("digest part %d: %w", i+1, err)
		}
	}
	return nil
}

func (n *Notifier) send(ctx context.Context, text, parseMode string) error {
	payload, err := json.Marshal(sendMessageRequest{ChatID: n.chatID, Text: text, ParseMode: parseMode})
	if err != nil {
		return fmt.Errorf("telegram: marshal: %w", err)
	}

	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", n.apiURL, n.token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("telegram: build request: %w", scrub(err))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("telegram: send failed: %w", scrub(err))
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var ar apiResponse
	_ = json.Unmarshal(body, &ar)

	if resp.StatusCode < 200 || resp.StatusCode > 299 || !ar.OK {
		desc := ar.Description
		if desc == "" {
			desc = strings.TrimSpace(string(truncate(body, 300)))
		}
		return fmt.Errorf("telegram: API error (http %d, code %d): %s", resp.StatusCode, ar.ErrorCode, desc)
	}
	return nil
}

// scrub removes the request URL from *url.Error values. The Bot API puts the
// secret token in the URL path, and net/http embeds the URL in its errors.
func scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func truncate(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}
