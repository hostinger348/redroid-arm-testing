package httpapi_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/zelodroid/control-plane/internal/events"
)

func dialStream(t *testing.T, e *testEnvironment, token, certificate string, since int64) *websocket.Conn {
	t.Helper()
	header := http.Header{"Authorization": {"Bearer " + token}}
	if certificate != "" {
		header.Set("X-ZeloDroid-Activation", certificate)
	}
	connection, _, err := websocket.DefaultDialer.Dial(websocketURL(e.server)+"?since="+strconv.FormatInt(since, 10), header)
	if err != nil {
		t.Fatalf("WebSocket upgrade since=%d: %v", since, err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

func readEvent(t *testing.T, connection *websocket.Conn) events.Event {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var event events.Event
	if err := connection.ReadJSON(&event); err != nil {
		t.Fatal(err)
	}
	return event
}

// TestEventStreamRejectsInvalidCursor locks the negative and non-numeric cursor
// rejection at the HTTP layer, before any WebSocket upgrade.
func TestEventStreamRejectsInvalidCursor(t *testing.T) {
	e := setupEnvironment(t)
	identity := e.seedIdentity(t, "cursor-invalid", "admin")
	for _, since := range []string{"-1", "abc"} {
		result := e.request(t, http.MethodGet, "/v1/events/stream?since="+since, identity.Token, nil, nil)
		requireStatus(t, result, 400)
	}
}

// TestEventStreamRejectsFutureCursor locks fail-closed rejection of a cursor
// ahead of the tenant's latest committed sequence.
func TestEventStreamRejectsFutureCursor(t *testing.T) {
	e := setupEnvironment(t)
	identity := e.seedIdentity(t, "cursor-future", "admin")
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", identity.Token, map[string]string{"name": "first"}, nil), 201)

	var latest int64
	if err := e.pool.QueryRow(context.Background(),
		`SELECT max(seq) FROM events WHERE tenant_id = $1`, identity.TenantID).Scan(&latest); err != nil {
		t.Fatalf("latest seq: %v", err)
	}

	result := e.request(t, http.MethodGet, "/v1/events/stream?since="+strconv.FormatInt(latest+1000, 10), identity.Token, nil, nil)
	requireStatus(t, result, 400)
}

// TestEventStreamForeignCursorDoesNotLeak proves a cursor taken from another
// tenant's sequence range still yields only the subscribing tenant's own events.
func TestEventStreamForeignCursorDoesNotLeak(t *testing.T) {
	e := setupEnvironment(t)
	a := e.seedIdentity(t, "cursor-foreign-a", "admin")
	b := e.seedIdentity(t, "cursor-foreign-b", "admin")

	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", b.Token, map[string]string{"name": "b-evt"}, nil), 201)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", a.Token, map[string]string{"name": "a-evt-1"}, nil), 201)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices", a.Token, map[string]string{"name": "a-evt-2"}, nil), 201)

	var bLatest int64
	if err := e.pool.QueryRow(context.Background(),
		`SELECT max(seq) FROM events WHERE tenant_id = $1`, b.TenantID).Scan(&bLatest); err != nil {
		t.Fatalf("b latest seq: %v", err)
	}

	connection := dialStream(t, e, a.Token, e.activations[a.Token], bLatest)
	first := readEvent(t, connection)
	second := readEvent(t, connection)
	if getDeviceName(t, first) != "a-evt-1" || getDeviceName(t, second) != "a-evt-2" {
		t.Fatalf("expected A's two events, got %s then %s", first.Payload, second.Payload)
	}

	// Nothing else may arrive: B's event must never cross the tenant boundary.
	_ = connection.SetReadDeadline(time.Now().Add(2 * time.Second))
	if messageType, _, err := connection.ReadMessage(); err == nil {
		t.Fatalf("foreign tenant event leaked into A's stream (message type %d)", messageType)
	}
}

func getDeviceName(t *testing.T, event events.Event) string {
	t.Helper()
	return decodeBody(t, event.Payload)["name"].(string)
}
