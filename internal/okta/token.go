package okta

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/cenkalti/backoff/v5"
	"github.com/okta/okta-sdk-golang/v8/okta"
)

// tokenPath is the org authorization server's token endpoint.
const tokenPath = "/oauth2/v1/token"

// tokenError is Okta refusing an access token request. The SDK reports
// every refusal as "Empty access token", without Okta's reason.
type tokenError struct {
	status      int
	code        string
	description string
	// retryAfter is when Okta's rate limit resets, for a 429.
	retryAfter time.Duration
}

func newTokenError(resp *http.Response, body []byte) *tokenError {
	// oauth errors and okta api errors have different fields
	var b struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		ErrorCode        string `json:"errorCode"`
		ErrorSummary     string `json:"errorSummary"`
	}
	_ = json.Unmarshal(body, &b)
	e := &tokenError{
		status:      resp.StatusCode,
		code:        cmp.Or(b.Error, b.ErrorCode),
		description: cmp.Or(b.ErrorDescription, b.ErrorSummary),
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if secs, err := okta.Get429BackoffTime(resp); err == nil && secs > 0 {
			e.retryAfter = time.Duration(secs) * time.Second
		}
	}
	return e
}

func (e *tokenError) Error() string {
	msg := fmt.Sprintf("failed to get okta access token: status %d", e.status)
	if e.code != "" {
		msg += " " + e.code
	}
	if e.description != "" {
		msg += ": " + e.description
	}
	return msg
}

// temporary reports whether Okta may grant the token if asked again.
func (e *tokenError) temporary() bool {
	return e.status == http.StatusTooManyRequests || e.status >= 500
}

// wait returns how long to wait before the next attempt: until Okta's rate
// limit resets, or 1, 2, then 4 seconds, and at most rateLimitMaxBackoff.
func (e *tokenError) wait(attempt int) time.Duration {
	d := e.retryAfter
	if d <= 0 {
		d = time.Second << (attempt - 1)
	}
	return min(d, rateLimitMaxBackoff*time.Second)
}

// tokenTransport returns a refused access token request as a tokenError.
// DPoP challenges pass through, since the SDK answers them.
type tokenTransport struct {
	base http.RoundTripper
}

func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || req.URL.Path != tokenPath || resp.StatusCode < 300 {
		return resp, err
	}

	// permanent, so the SDK returns the error instead of resending the
	// same client assertion, which Okta accepts only once
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if err != nil {
		return nil, backoff.Permanent(fmt.Errorf("failed to read okta access token response: %w", err))
	}
	tokenErr := newTokenError(resp, body)
	if tokenErr.code == "invalid_dpop_proof" || tokenErr.code == "use_dpop_nonce" {
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return resp, nil
	}
	return nil, backoff.Permanent(tokenErr)
}

// retry calls fn again while Okta's token endpoint is rate limited or
// failing, up to rateLimitMaxRetries times; each call signs a new client
// assertion. Once a call fails every retry, later calls aren't retried
// until one succeeds, so an outage doesn't hold up every group in a sync.
func retry[T any](ctx context.Context, c *Client, fn func() (T, error)) (T, error) {
	for attempt := 1; ; attempt++ {
		v, err := fn()
		tokenErr, ok := errors.AsType[*tokenError](err)
		if !ok || !tokenErr.temporary() {
			if err == nil {
				c.tokenFailing.Store(false)
			}
			return v, err
		}
		if attempt > rateLimitMaxRetries || c.tokenFailing.Load() {
			c.tokenFailing.Store(true)
			return v, err
		}
		if c.sleep(ctx, tokenErr.wait(attempt)) != nil {
			return v, err
		}
	}
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}
