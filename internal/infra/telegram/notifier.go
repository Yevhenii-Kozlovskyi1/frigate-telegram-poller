// Package telegram is the adapter that implements domain.Notifier
// using the Telegram Bot API.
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

var _ domain.Notifier = (*Notifier)(nil)

type sendMessageRequest struct {
	ChatID string `json:"chat_id"`
	Text   string `json:"text"`
}

type apiResponse struct {
	OK          bool   `json:"ok"`
	ErrorCode   int    `json:"error_code"`
	Description string `json:"description"`
}

func (n *Notifier) Notify(ctx context.Context, ev domain.Event) error {
	payload, err := json.Marshal(sendMessageRequest{ChatID: n.chatID, Text: FormatMessage(ev)})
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
