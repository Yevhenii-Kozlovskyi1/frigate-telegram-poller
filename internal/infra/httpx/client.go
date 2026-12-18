// Package httpx builds *http.Client instances with sane defaults and retries.
package httpx

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"time"
)

type Options struct {
	// Timeout is the overall per-request deadline, including retries.
	Timeout time.Duration
	// InsecureSkipVerify disables TLS verification (self-signed Frigate certs).
	InsecureSkipVerify bool
	// MaxRetries is the number of retries after the first attempt.
	MaxRetries int
	// Backoff is the base delay; it doubles on every retry.
	Backoff time.Duration
}

func NewClient(o Options) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: o.InsecureSkipVerify, // #nosec G402 -- explicit opt-in via FRIGATE_VERIFY_TLS=false
	}
	return &http.Client{
		Timeout: o.Timeout,
		Transport: &retryTransport{
			base:       base,
			maxRetries: o.MaxRetries,
			backoff:    o.Backoff,
		},
	}
}

// retryTransport retries 502/503/504 responses and, for idempotent methods
// only, transport-level errors. Non-idempotent requests are never re-sent
// after an ambiguous network failure to avoid duplicate side effects.
type retryTransport struct {
	base       http.RoundTripper
	maxRetries int
	backoff    time.Duration
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		attemptReq := req
		if attempt > 0 && hasBody(req) {
			body, err := req.GetBody()
			if err != nil {
				return nil, err
			}
			attemptReq = req.Clone(req.Context())
			attemptReq.Body = body
		}

		resp, err := t.base.RoundTrip(attemptReq)
		if attempt >= t.maxRetries || !t.retryable(req, resp, err) {
			return resp, err
		}

		if resp != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
		if err := sleep(req.Context(), t.backoff<<attempt); err != nil {
			return nil, err
		}
	}
}

func (t *retryTransport) retryable(req *http.Request, resp *http.Response, err error) bool {
	if req.Context().Err() != nil {
		return false
	}
	if hasBody(req) && req.GetBody == nil {
		return false // cannot replay the body
	}
	if err != nil {
		return req.Method == http.MethodGet || req.Method == http.MethodHead
	}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func hasBody(req *http.Request) bool { return req.Body != nil && req.Body != http.NoBody }

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
