package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

var eventUpgrader = websocket.Upgrader{
	HandshakeTimeout: 5 * time.Second,
	ReadBufferSize:   4096,
	WriteBufferSize:  16 * 1024,
	CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true // non-browser clients such as the CLI
		}
		parsed, err := url.Parse(origin)
		if err != nil {
			return false
		}
		return strings.EqualFold(parsed.Host, r.Host)
	},
}

// eventStream upgrades to WebSocket and sends durable events. The `since`
// parameter (or Last-Event-ID header) is the last sequence the client already
// processed; every event after it is replayed before live polling begins.
func (a *API) eventStream(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	since, provided, err := streamSequence(r)
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	latest, err := a.events.LatestSeq(r.Context(), principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if !provided {
		since = latest
	} else if since > latest {
		// A cursor ahead of the tenant's last committed sequence would silently
		// skip every subsequent event, so fail closed instead of replaying from
		// a position that cannot exist.
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "since is ahead of the latest event sequence for this tenant")
		return
	}

	connection, err := eventUpgrader.Upgrade(w, r, w.Header())
	if err != nil {
		// The upgrader has already written an HTTP error.
		a.logger.Warn("event stream upgrade failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
		return
	}
	defer connection.Close()
	connection.SetReadLimit(1024)
	_ = connection.SetReadDeadline(time.Now().Add(70 * time.Second))
	connection.SetPongHandler(func(string) error {
		return connection.SetReadDeadline(time.Now().Add(70 * time.Second))
	})

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := connection.ReadMessage(); err != nil {
				return
			}
		}
	}()

	lastSeq := since
	replayed, err := a.sendEvents(r, connection, principal, &lastSeq)
	if err != nil {
		a.logger.Warn("event replay failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
		return
	}
	a.logger.Debug("event stream connected",
		slog.String("tenant_id", principal.TenantID.String()),
		slog.Int64("since", since),
		slog.Int("replayed", replayed))

	poll := time.NewTicker(a.cfg.EventPollInterval)
	defer poll.Stop()
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-closed:
			return
		case <-poll.C:
			if _, err := a.sendEvents(r, connection, principal, &lastSeq); err != nil {
				a.logger.Debug("event stream closed", slog.Any("error", err))
				return
			}
		case <-ping.C:
			_ = connection.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := connection.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (a *API) sendEvents(r *http.Request, connection *websocket.Conn, principal auth.Principal, lastSeq *int64) (int, error) {
	sent := 0
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		if !a.canReadEvents(ctx, principal) {
			cancel()
			_ = connection.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "stream authorization ended"),
				time.Now().Add(time.Second))
			return sent, auth.ErrInvalidToken
		}
		if principal.IsHuman() {
			if err := a.licenses.AuthorizeClient(ctx, a.issuer, r.Header.Get(activationHeader), principal.TenantID, principal.SubjectID); err != nil {
				cancel()
				_ = connection.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "stream authorization ended"),
					time.Now().Add(time.Second))
				return sent, err
			}
		}
		batch, err := a.events.List(ctx, principal.TenantID, *lastSeq, 500)
		cancel()
		if err != nil {
			return sent, err
		}
		for _, event := range batch {
			deadline := time.Now().Add(15 * time.Second)
			if principal.ExpiresAt.Before(deadline) {
				deadline = principal.ExpiresAt
			}
			_ = connection.SetWriteDeadline(deadline)
			if err := connection.WriteJSON(event); err != nil {
				return sent, err
			}
			*lastSeq = event.Seq
			sent++
		}
		if len(batch) < 500 {
			return sent, nil
		}
	}
}

func (a *API) canReadEvents(ctx context.Context, principal auth.Principal) bool {
	if !a.now().Before(principal.ExpiresAt) {
		return false
	}
	if !principal.IsHuman() {
		var allowed bool
		err := a.pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM service_account_keys k
				JOIN service_accounts sa ON sa.id = k.service_account_id
				JOIN tenants t ON t.id = sa.tenant_id
				WHERE k.id = $1 AND sa.id = $2 AND sa.tenant_id = $3
				AND k.revoked_at IS NULL AND k.expires_at > now()
				AND sa.status = 'active' AND t.status = 'active' AND $4 = ANY(sa.scopes)
			)`, principal.ServiceKeyID, principal.SubjectID, principal.TenantID, auth.ScopeDeviceRead).Scan(&allowed)
		return err == nil && allowed
	}
	revoked, err := a.auth.AccessTokenRevoked(ctx, principal.TokenID)
	if err != nil || revoked {
		return false
	}
	user, membership, tenant, role, err := a.auth.MembershipState(ctx, principal.SubjectID, principal.TenantID)
	_, validRole := auth.ScopesForRole(role)
	return err == nil && validRole && user == "active" && membership == "active" && tenant == "active"
}

func streamSequence(r *http.Request) (int64, bool, error) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = strings.TrimSpace(r.URL.Query().Get("since"))
	}
	if raw == "" {
		return 0, false, nil
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq < 0 {
		return 0, false, &invalidSequenceError{}
	}
	return seq, true, nil
}

type invalidSequenceError struct{}

func (*invalidSequenceError) Error() string {
	return "since must be a non-negative event sequence number"
}
