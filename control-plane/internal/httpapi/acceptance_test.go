package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/events"
)

func requireStatus(t *testing.T, result httpResult, status int) {
	t.Helper()
	if result.Status != status {
		t.Fatalf("status = %d, want %d", result.Status, status)
	}
}

func TestHealthAndFirebaseExchange(t *testing.T) {
	e := setupEnvironment(t)
	for _, path := range []string{"/health", "/v1/health"} {
		response := e.request(t, http.MethodGet, path, "", nil, map[string]string{"X-Request-ID": "phase2-acceptance"})
		requireStatus(t, response, 200)
		if response.Headers.Get("X-Request-ID") != "phase2-acceptance" {
			t.Fatal("missing correlation ID")
		}
	}
	identity := e.seedIdentity(t, "firebase-user", "admin")
	path := "/v1/auth/firebase/exchange"
	requireStatus(t, e.request(t, http.MethodPost, path, "", map[string]string{"id_token": "invalid"}, nil), 401)
	requireStatus(t, e.request(t, http.MethodPost, path, "", map[string]string{"id_token": e.firebaseToken(t, "unregistered")}, nil), 403)
	response := e.request(t, http.MethodPost, path, "", map[string]string{"id_token": e.firebaseToken(t, "firebase-user")}, nil)
	requireStatus(t, response, 200)
	body := decodeBody(t, response.Body)
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	claims, err := e.issuer.Parse(access)
	if err != nil || claims.TenantID != identity.TenantID.String() || claims.Subject != identity.UserID.String() ||
		claims.Issuer != "fleet-auth" || len(claims.Audience) != 1 || claims.Audience[0] != "fleet-api" ||
		claims.ExpiresAt.Sub(claims.IssuedAt.Time) != 15*time.Minute {
		t.Fatal("exchange did not return a valid tenant-scoped 15-minute JWT")
	}
	requireStatus(t, e.request(t, http.MethodGet, "/v1/auth/me", access, nil, nil), 200)
	refreshPath := "/v1/auth/refresh"
	tokenID, _, err := auth.ParseRefreshToken(refresh)
	if err != nil {
		t.Fatal(err)
	}
	incorrectSecret, err := auth.GenerateRefreshToken(tokenID)
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, e.request(t, http.MethodPost, refreshPath, "", map[string]string{"refresh_token": incorrectSecret}, nil), 401)
	rotated := e.request(t, http.MethodPost, refreshPath, "", map[string]string{"refresh_token": refresh}, nil)
	requireStatus(t, rotated, 200)
	next, _ := decodeBody(t, rotated.Body)["refresh_token"].(string)
	if next == "" || next == refresh {
		t.Fatal("refresh credential was not rotated")
	}
	requireStatus(t, e.request(t, http.MethodPost, refreshPath, "", map[string]string{"refresh_token": refresh}, nil), 401)
	requireStatus(t, e.request(t, http.MethodPost, refreshPath, "", map[string]string{"refresh_token": next}, nil), 401)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/logout", access, nil, nil), 204)
	requireStatus(t, e.request(t, http.MethodGet, "/v1/auth/me", access, nil, nil), 401)
}

func TestServiceAccountLifecycle(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "service-owner", "admin")
	other := e.seedIdentity(t, "other-owner", "admin")
	path := "/v1/auth/service-accounts"
	headers := map[string]string{"Idempotency-Key": "service-create-1"}
	input := map[string]any{"name": "Local CI", "scopes": []string{"devices:read"}}
	response := e.request(t, http.MethodPost, path, admin.Token, input, headers)
	requireStatus(t, response, 201)
	body := decodeBody(t, response.Body)
	key, _ := body["key"].(string)
	if !strings.HasPrefix(key, "fleet_sa_") {
		t.Fatal("missing one-time service credential")
	}
	account := body["service_account"].(map[string]any)["id"].(string)
	replay := e.request(t, http.MethodPost, path, admin.Token, input, headers)
	requireStatus(t, replay, 201)
	if replay.Headers.Get("Idempotent-Replayed") != "true" || strings.Contains(string(replay.Body), key) ||
		decodeBody(t, replay.Body)["key_redacted"] != true {
		t.Fatal("replay must return metadata without the key")
	}
	requireStatus(t, e.request(t, http.MethodPost, path, admin.Token, map[string]any{"name": "Different", "scopes": []string{"devices:read"}}, headers), 409)
	requireStatus(t, e.request(t, http.MethodGet, "/v1/devices", key, nil, nil), 200)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", key, map[string]string{"name": "forbidden"}, nil), 403)
	requireStatus(t, e.request(t, http.MethodGet, path, key, nil, nil), 403)
	requireStatus(t, e.request(t, http.MethodDelete, path+"/"+account, other.Token, nil, nil), 404)
	rotated := e.request(t, http.MethodPost, path+"/"+account+"/rotate", admin.Token, nil, nil)
	requireStatus(t, rotated, 200)
	next, _ := decodeBody(t, rotated.Body)["key"].(string)
	if next == "" || next == key {
		t.Fatal("rotation did not issue a new key")
	}
	requireStatus(t, e.request(t, http.MethodGet, "/v1/devices", key, nil, nil), 200)
	requireStatus(t, e.request(t, http.MethodGet, "/v1/devices", next, nil, nil), 200)
	requireStatus(t, e.request(t, http.MethodDelete, path+"/"+account, admin.Token, nil, nil), 200)
	requireStatus(t, e.request(t, http.MethodGet, "/v1/devices", key, nil, nil), 401)
	requireStatus(t, e.request(t, http.MethodGet, "/v1/devices", next, nil, nil), 401)
	var count int
	err := e.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM audit_entries
		WHERE tenant_id = $1 AND actor_id = $2 AND action = 'api.request' AND status_code IN (200, 403)`,
		admin.TenantID, account).Scan(&count)
	if err != nil || count != 5 {
		t.Fatalf("service-account audit count = %d, err = %v", count, err)
	}
}

func TestWebSocketReconnectReplay(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "stream-owner", "admin")
	other := e.seedIdentity(t, "stream-other", "admin")
	dial := func(since int64) *websocket.Conn {
		t.Helper()
		header := http.Header{"Authorization": {"Bearer " + admin.Token}, "X-Request-ID": {"phase2-websocket"}}
		header.Set("X-ZeloDroid-Activation", admin.Certificate)
		connection, response, err := websocket.DefaultDialer.Dial(websocketURL(e.server)+"?since="+strconv.FormatInt(since, 10), header)
		if err != nil {
			t.Fatalf("WebSocket upgrade: %v", err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		if response.Header.Get("X-Request-ID") != "phase2-websocket" {
			t.Fatal("WebSocket upgrade did not echo the correlation ID")
		}
		return connection
	}
	publish := func(name string, token string) {
		t.Helper()
		requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", token, map[string]string{"name": name}, nil), 201)
	}
	read := func(connection *websocket.Conn, name string) events.Event {
		t.Helper()
		if err := connection.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var event events.Event
		if err := connection.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if event.Type != "device.created" || decodeBody(t, event.Payload)["name"] != name {
			t.Fatalf("unexpected event: %s %s", event.Type, event.Payload)
		}
		return event
	}
	firstSocket := dial(0)
	publish("first", admin.Token)
	first := read(firstSocket, "first")
	_ = firstSocket.Close()
	publish("different-tenant", other.Token)
	publish("missed", admin.Token)
	reconnected := dial(first.Seq)
	second := read(reconnected, "missed")
	publish("live", admin.Token)
	third := read(reconnected, "live")
	if first.Seq >= second.Seq || second.Seq >= third.Seq {
		t.Fatal("event sequences must increase")
	}
	var count int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE tenant_id = $1`, admin.TenantID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("tenant event count = %d, err = %v", count, err)
	}
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/logout", admin.Token, nil, nil), 204)
	_ = reconnected.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := reconnected.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
		t.Fatalf("stream remained authorized after logout: %v", err)
	}
}

func TestConcurrentIdempotentDeviceCreate(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "concurrent-owner", "admin")
	headers := map[string]string{"Idempotency-Key": "concurrent-create"}
	input := map[string]string{"name": "concurrent device"}
	var results [2]httpResult
	var requestErrors [2]error
	var group sync.WaitGroup
	for index := range results {
		group.Go(func() {
			results[index], requestErrors[index] = e.doRequest(http.MethodPost, "/v1/devices", admin.Token, input, headers)
		})
	}
	group.Wait()
	replays := 0
	var deviceID any
	for index, result := range results {
		if requestErrors[index] != nil {
			t.Fatal(requestErrors[index])
		}
		requireStatus(t, result, 201)
		if result.Headers.Get("Idempotent-Replayed") == "true" {
			replays++
		}
		id := decodeBody(t, result.Body)["device"].(map[string]any)["id"]
		if deviceID != nil && id != deviceID {
			t.Fatal("concurrent retry returned another device")
		}
		deviceID = id
	}
	var count int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE tenant_id = $1`, admin.TenantID).Scan(&count); err != nil || count != 1 || replays != 1 {
		t.Fatalf("event count = %d, replay count = %d, err = %v", count, replays, err)
	}
}

func TestEventCursorCannotSkipAnUncommittedPublish(t *testing.T) {
	e := setupEnvironment(t)
	identity := e.seedIdentity(t, "event-order", "viewer")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	firstSequence, err := events.Publish(ctx, first, identity.TenantID, "test.first", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(ctx)
	if _, err := second.Exec(ctx, `SET LOCAL lock_timeout = '100ms'`); err != nil {
		t.Fatal(err)
	}
	if _, err := events.Publish(ctx, second, identity.TenantID, "test.second", nil); err == nil {
		t.Fatal("a later event could publish ahead of an uncommitted event")
	} else {
		var postgresError *pgconn.PgError
		if !errors.As(err, &postgresError) || postgresError.Code != "55P03" {
			t.Fatalf("expected the event to wait for the tenant lock: %v", err)
		}
	}
	if err := second.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	secondSequence, err := events.Publish(ctx, e.pool, identity.TenantID, "test.second", nil)
	if err != nil || secondSequence <= firstSequence {
		t.Fatalf("event ordering failed: %d then %d (%v)", firstSequence, secondSequence, err)
	}
}
