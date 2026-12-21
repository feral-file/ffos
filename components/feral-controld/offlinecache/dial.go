package offlinecache

import (
	"context"
	"fmt"
	go_http "net/http"
	"time"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/wrapper"
)

// defaultDialTimeout bounds the whole targets-fetch + websocket-dial
// sequence below, on top of whatever deadline the caller's ctx already
// carries, so a capture Chromium DevTools HTTP endpoint or websocket
// upgrade that hangs (accepts the connection but never completes it)
// cannot wedge a caller that passed a long-lived context.
const defaultDialTimeout = 15 * time.Second

// DialPageSession discovers endpoint's first "page" DevTools target (via
// the HTTP /json target-list endpoint every Chromium DevTools instance
// exposes) and dials an event-driven CDPSession to it. Shared by offline
// capture and the L1 media-health render, both against controld's own
// headless capture browser.
func DialPageSession(
	ctx context.Context,
	endpoint string,
	httpClient wrapper.HTTPClient,
	dialer wrapper.WebSocketDialer,
	jsonWrapper wrapper.JSON,
	ioWrapper wrapper.IO,
	logger *zap.Logger,
) (CDPSession, error) {
	return dialPageSessionWithTimeout(ctx, endpoint, httpClient, dialer, jsonWrapper, ioWrapper, logger, defaultDialTimeout)
}

// dialPageSessionWithTimeout is DialPageSession's actual implementation,
// with an injectable dialTimeout so tests can pin the wedged-endpoint
// ceiling behavior without waiting out the real production timeout —
// mirrors newCDPSessionWithTimeout's same pattern in cdpsession.go.
func dialPageSessionWithTimeout(
	ctx context.Context,
	endpoint string,
	httpClient wrapper.HTTPClient,
	dialer wrapper.WebSocketDialer,
	jsonWrapper wrapper.JSON,
	ioWrapper wrapper.IO,
	logger *zap.Logger,
	dialTimeout time.Duration,
) (CDPSession, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	req, err := httpClient.NewRequest(go_http.MethodGet, endpoint+"/json", nil)
	if err != nil {
		return nil, fmt.Errorf("build targets request: %w", err)
	}
	resp, err := httpClient.Do(req.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("fetch targets: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := ioWrapper.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read targets: %w", err)
	}

	var targets []struct {
		Type                 string `json:"type"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := jsonWrapper.Unmarshal(body, &targets); err != nil {
		return nil, fmt.Errorf("parse targets: %w", err)
	}

	// Require EXACTLY one page target rather than taking the first one:
	// DevTools /json target ordering is not stable, and a second page
	// (a popup, a background page, an about:blank the runtime opened)
	// would otherwise make this attach to a nondeterministic page, and
	// capture could navigate the wrong headless page.
	var wsURL string
	pageTargets := 0
	for _, t := range targets {
		if t.Type == "page" {
			pageTargets++
			wsURL = t.WebSocketDebuggerURL
		}
	}
	if pageTargets == 0 {
		return nil, fmt.Errorf("no page target found at %s", endpoint)
	}
	if pageTargets > 1 {
		return nil, fmt.Errorf("multiple page targets found at %s (%d); refusing to attach to a nondeterministic one", endpoint, pageTargets)
	}

	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("dial page target: %w", err)
	}
	return NewCDPSession(conn, jsonWrapper, logger), nil
}
