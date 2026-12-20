package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var latencyBuckets = []int{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 15000, 30000, 60000, 90000, 300000, 3600000}

func latencyBucket(ms float64) int {
	for _, bucket := range latencyBuckets {
		if ms <= float64(bucket) {
			return bucket
		}
	}
	return 0 // +Inf
}

func routePattern(r *http.Request) string {
	if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
		return rc.RoutePattern()
	}
	return "unknown"
}

func (a *API) traceHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := propagation.TraceContext{}.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := otel.Tracer("zelodroid/http").Start(ctx, "HTTP "+r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer func() {
			span.SetName(r.Method + " " + routePattern(r))
			span.SetAttributes(attribute.String("http.route", routePattern(r)), attribute.String("request.id", httpx.RequestIDFrom(ctx)))
			span.End()
		}()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *API) recordHTTP(r *http.Request, status int, duration time.Duration) {
	if a.pool == nil || routePattern(r) == "/v1/health/metrics" {
		return
	}
	ms := float64(duration) / float64(time.Millisecond)
	trace.SpanFromContext(r.Context()).SetAttributes(attribute.Int("http.response.status_code", status))
	method := r.Method
	switch method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
	default:
		method = "OTHER"
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
	defer cancel()
	violation := 0
	if ms >= 500 {
		violation = 1
	}
	_, err := a.pool.Exec(ctx, `INSERT INTO telemetry_http_minute(minute,method,route,status,bucket_ms,samples,duration_ms,threshold_violations_500) VALUES(date_trunc('minute',now()),$1,$2,$3,$4,1,$5,$6) ON CONFLICT(minute,method,route,status,bucket_ms) DO UPDATE SET samples=telemetry_http_minute.samples+1,duration_ms=telemetry_http_minute.duration_ms+EXCLUDED.duration_ms,threshold_violations_500=telemetry_http_minute.threshold_violations_500+EXCLUDED.threshold_violations_500`, method, routePattern(r), status, latencyBucket(ms), ms, violation)
	if err != nil {
		a.logger.Debug("request telemetry unavailable", "request_id", httpx.RequestIDFrom(r.Context()))
	}
}

type deviceTelemetry struct {
	DeviceID         uuid.UUID `json:"device_id"`
	LeaseID          uuid.UUID `json:"lease_id"`
	ObservedAt       time.Time `json:"observed_at"`
	CPUSeconds       float64   `json:"cpu_seconds"`
	MemoryBytes      int64     `json:"memory_bytes"`
	RXBytes          int64     `json:"rx_bytes"`
	TXBytes          int64     `json:"tx_bytes"`
	GatewayLatencyMS *float64  `json:"gateway_latency_ms"`
	GatewayUp        bool      `json:"gateway_up"`
}

func (a *API) recordDeviceTelemetry(ctx context.Context, worker uuid.UUID, samples []deviceTelemetry) error {
	if len(samples) > 100 {
		return fmt.Errorf("too many telemetry samples")
	}
	if len(samples) == 0 {
		return nil
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, s := range samples {
		if s.DeviceID == uuid.Nil || s.LeaseID == uuid.Nil || s.CPUSeconds < 0 || s.MemoryBytes < 0 || s.RXBytes < 0 || s.TXBytes < 0 || (s.GatewayLatencyMS != nil && (*s.GatewayLatencyMS < 0 || *s.GatewayLatencyMS > 60000)) || s.ObservedAt.Before(time.Now().Add(-2*time.Minute)) || s.ObservedAt.After(time.Now().Add(time.Minute)) {
			continue
		}
		result, err := tx.Exec(ctx, `INSERT INTO telemetry_devices(lease_id,worker_id,profile_id,sampled_at,cpu_seconds,memory_bytes,rx_bytes,tx_bytes,gateway_latency_ms,gateway_up) SELECT id,worker_id,profile_id,$4,$5,$6,$7,$8,$9,$10 FROM leases WHERE id=$1 AND profile_id=$2 AND worker_id=$3 AND state='active' AND expires_at>now() ON CONFLICT(lease_id) DO UPDATE SET sampled_at=EXCLUDED.sampled_at,cpu_seconds=EXCLUDED.cpu_seconds,memory_bytes=EXCLUDED.memory_bytes,rx_bytes=EXCLUDED.rx_bytes,tx_bytes=EXCLUDED.tx_bytes,gateway_latency_ms=EXCLUDED.gateway_latency_ms,gateway_up=EXCLUDED.gateway_up WHERE telemetry_devices.sampled_at<EXCLUDED.sampled_at`, s.LeaseID, s.DeviceID, worker, s.ObservedAt, s.CPUSeconds, s.MemoryBytes, s.RXBytes, s.TXBytes, s.GatewayLatencyMS, s.GatewayUp)
		if err != nil {
			return err
		}
		if result.RowsAffected() > 0 && s.GatewayLatencyMS != nil {
			if _, err := tx.Exec(ctx, `INSERT INTO telemetry_gateway_latency(profile_id,bucket_ms,samples,duration_ms) VALUES($1,$2,1,$3) ON CONFLICT(profile_id,bucket_ms) DO UPDATE SET samples=telemetry_gateway_latency.samples+1,duration_ms=telemetry_gateway_latency.duration_ms+EXCLUDED.duration_ms`, s.DeviceID, latencyBucket(*s.GatewayLatencyMS), *s.GatewayLatencyMS); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func metricsAllowed(r *http.Request) bool {
	if token := os.Getenv("ZELODROID_METRICS_TOKEN"); token != "" {
		return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	return err == nil && net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
}

func (a *API) readiness(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	ready := a.readinessStatus(ctx)
	status := http.StatusOK
	if !ready {
		status = http.StatusServiceUnavailable
	}
	httpx.WriteJSON(w, status, map[string]bool{"ready": ready})
}

func (a *API) readinessStatus(ctx context.Context) bool {
	ready := a.pool.Ping(ctx) == nil && db.RequireCurrent(ctx, a.pool) == nil
	var stale int
	if ready {
		if err := a.pool.QueryRow(ctx, `SELECT count(*) FROM workers WHERE (status='online' OR active_profiles>0) AND (status='offline' OR last_heartbeat_at IS NULL OR last_heartbeat_at<now()-interval '90 seconds')`).Scan(&stale); err != nil || stale > 0 {
			ready = false
		}
	}
	if ready {
		store, err := configuredArtifactStore()
		if err != nil {
			ready = false
		} else if store != nil {
			exists, err := store.client.BucketExists(ctx, store.bucket)
			ready = err == nil && exists
		}
	}
	return ready
}

type histogram struct {
	counts map[int]int64
	sum    float64
	total  int64
}

func (h *histogram) add(bucket int, count int64, sum float64) {
	if h.counts == nil {
		h.counts = map[int]int64{}
	}
	h.counts[bucket] += count
	h.total += count
	h.sum += sum
}
func (h histogram) export(out *bytes.Buffer, name, labels string, scale float64) {
	var count int64
	for _, b := range latencyBuckets {
		count += h.counts[b]
		fmt.Fprintf(out, "%s_bucket{%s%sle=%q} %d\n", name, labels, separator(labels), strconv.FormatFloat(float64(b)*scale, 'f', -1, 64), count)
	}
	fmt.Fprintf(out, "%s_bucket{%s%sle=\"+Inf\"} %d\n%s_count{%s} %d\n%s_sum{%s} %g\n", name, labels, separator(labels), h.total, name, labels, h.total, name, labels, h.sum*scale)
}
func separator(labels string) string {
	if labels == "" {
		return ""
	}
	return ","
}

func (a *API) metrics(w http.ResponseWriter, r *http.Request) {
	if !metricsAllowed(r) {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Metrics authentication required.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	if err := a.writeMetrics(ctx, &out); err != nil {
		httpx.Fail(w, r, http.StatusServiceUnavailable, "unavailable", "Metrics are unavailable.")
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write(groupMetricFamilies(out.String()))
}

// Prometheus text exposition requires all samples of one family to be
// contiguous, with its TYPE preceding the first sample.
func groupMetricFamilies(raw string) []byte {
	var order []string
	families := map[string][]string{}
	types := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# TYPE ") {
			fields := strings.Fields(line)
			if len(fields) == 4 {
				types[fields[2]] = fields[3]
			}
			continue
		}
		name := line
		if end := strings.IndexAny(line, "{ \t"); end >= 0 {
			name = line[:end]
		}
		family := name
		for _, suffix := range []string{"_bucket", "_count", "_sum"} {
			if strings.HasSuffix(name, suffix) {
				base := strings.TrimSuffix(name, suffix)
				if types[base] == "histogram" {
					family = base
					break
				}
			}
		}
		if _, ok := families[family]; !ok {
			order = append(order, family)
		}
		families[family] = append(families[family], line)
	}
	var out strings.Builder
	for _, family := range order {
		if kind := types[family]; kind != "" {
			fmt.Fprintf(&out, "# TYPE %s %s\n", family, kind)
		}
		for _, line := range families[family] {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}
	return []byte(out.String())
}

func prometheusLabel(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(value) + `"`
}

func (a *API) writeMetrics(ctx context.Context, out *bytes.Buffer) error {
	for _, metric := range []struct{ name, kind string }{{"orchestrator_requests_total", "counter"}, {"http_request_duration_seconds", "histogram"}, {"scheduler_queue_depth", "gauge"}, {"worker_devices_active", "gauge"}, {"device_up", "gauge"}, {"device_network_bytes_total", "counter"}, {"device_cpu_seconds_total", "counter"}, {"device_memory_bytes", "gauge"}, {"gateway_upstream_latency_ms", "histogram"}, {"session_duration_seconds", "histogram"}, {"session_failures_total", "counter"}, {"boot_duration_seconds", "histogram"}} {
		fmt.Fprintf(out, "# TYPE %s %s\n", metric.name, metric.kind)
	}
	rows, err := a.pool.Query(ctx, `SELECT method,route,status,bucket_ms,sum(samples)::bigint,sum(duration_ms) FROM telemetry_http_minute GROUP BY method,route,status,bucket_ms`)
	if err != nil {
		return err
	}
	httpH := map[string]*histogram{}
	for rows.Next() {
		var method, path string
		var status, bucket int
		var n int64
		var sum float64
		if err = rows.Scan(&method, &path, &status, &bucket, &n, &sum); err != nil {
			rows.Close()
			return err
		}
		labels := fmt.Sprintf("method=%q,path=%q,status=%q", method, path, strconv.Itoa(status))
		if httpH[labels] == nil {
			httpH[labels] = &histogram{}
		}
		httpH[labels].add(bucket, n, sum)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for labels, h := range httpH {
		fmt.Fprintf(out, "orchestrator_requests_total{%s} %d\n", labels, h.total)
		h.export(out, "http_request_duration_seconds", labels, .001)
	}
	var queue int
	if err := a.pool.QueryRow(ctx, `SELECT count(*) FROM workflow_sessions WHERE rolling_state='waiting'`).Scan(&queue); err != nil {
		return err
	}
	fmt.Fprintf(out, "scheduler_queue_depth %d\n", queue)
	rows, err = a.pool.Query(ctx, `SELECT id,active_profiles FROM workers`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var count int
		if err = rows.Scan(&id, &count); err != nil {
			rows.Close()
			return err
		}
		fmt.Fprintf(out, "worker_devices_active{worker=%q} %d\n", id.String(), count)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = a.pool.Query(ctx, `WITH totals AS (SELECT profile_id,sum(cpu_seconds) cpu,sum(rx_bytes)::bigint rx,sum(tx_bytes)::bigint tx FROM telemetry_devices GROUP BY profile_id) SELECT p.id,COALESCE(t.gateway_up AND t.sampled_at>now()-interval '60 seconds',false),COALESCE(totals.cpu,0),COALESCE(t.memory_bytes,0),COALESCE(totals.rx,0),COALESCE(totals.tx,0) FROM profiles p LEFT JOIN leases l ON l.profile_id=p.id AND l.state='active' AND l.expires_at>now() LEFT JOIN telemetry_devices t ON t.lease_id=l.id LEFT JOIN totals ON totals.profile_id=p.id WHERE p.state<>'destroyed'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		var up bool
		var cpu float64
		var memory, rx, tx int64
		if err = rows.Scan(&id, &up, &cpu, &memory, &rx, &tx); err != nil {
			rows.Close()
			return err
		}
		value := 0
		if up {
			value = 1
		}
		fmt.Fprintf(out, "device_up{id=%q} %d\ndevice_cpu_seconds_total{id=%q} %g\ndevice_memory_bytes{id=%q} %d\ndevice_network_bytes_total{id=%q,direction=\"rx\"} %d\ndevice_network_bytes_total{id=%q,direction=\"tx\"} %d\n", id.String(), value, id.String(), cpu, id.String(), memory, id.String(), rx, id.String(), tx)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	rows, err = a.pool.Query(ctx, `SELECT profile_id,bucket_ms,samples,duration_ms FROM telemetry_gateway_latency`)
	if err != nil {
		return err
	}
	gatewayH := map[string]*histogram{}
	for rows.Next() {
		var id uuid.UUID
		var bucket int
		var n int64
		var sum float64
		if err = rows.Scan(&id, &bucket, &n, &sum); err != nil {
			rows.Close()
			return err
		}
		labels := fmt.Sprintf("id=%q", id.String())
		if gatewayH[labels] == nil {
			gatewayH[labels] = &histogram{}
		}
		gatewayH[labels].add(bucket, n, sum)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for labels, h := range gatewayH {
		h.export(out, "gateway_upstream_latency_ms", labels, 1)
	}
	rows, err = a.pool.Query(ctx, `SELECT left(COALESCE(workflow->>'name','script'),80),extract(epoch from (completed_at-created_at))*1000,state FROM workflow_sessions WHERE completed_at IS NOT NULL`)
	if err != nil {
		return err
	}
	sessionH := map[string]*histogram{}
	failures := map[string]int{}
	for rows.Next() {
		var suite, state string
		var ms float64
		if err = rows.Scan(&suite, &ms, &state); err != nil {
			rows.Close()
			return err
		}
		labels := "suite=" + prometheusLabel(suite)
		if sessionH[labels] == nil {
			sessionH[labels] = &histogram{}
		}
		sessionH[labels].add(latencyBucket(ms), 1, ms)
		if state == "failed" || state == "cancelled" {
			failures[state]++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for labels, h := range sessionH {
		h.export(out, "session_duration_seconds", labels, .001)
	}
	for reason, count := range failures {
		fmt.Fprintf(out, "session_failures_total{reason=%q} %d\n", reason, count)
	}
	rows, err = a.pool.Query(ctx, `SELECT type,CASE WHEN jsonb_typeof(result->'boot_seconds')='number' THEN (result->>'boot_seconds')::double precision*1000 ELSE extract(epoch from(completed_at-dispatched_at))*1000 END FROM worker_commands WHERE type IN ('device.start','backup.restore') AND state='succeeded' AND completed_at IS NOT NULL AND dispatched_at IS NOT NULL`)
	if err != nil {
		return err
	}
	bootH := map[string]*histogram{}
	for rows.Next() {
		var kind string
		var ms float64
		if err = rows.Scan(&kind, &ms); err != nil {
			rows.Close()
			return err
		}
		labels := fmt.Sprintf("snapshot=%q", strconv.FormatBool(kind == "backup.restore"))
		if bootH[labels] == nil {
			bootH[labels] = &histogram{}
		}
		bootH[labels].add(latencyBucket(ms), 1, ms)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for labels, h := range bootH {
		h.export(out, "boot_duration_seconds", labels, .001)
	}
	var success, total int64
	if err := a.pool.QueryRow(ctx, `SELECT COALESCE(sum(samples) FILTER(WHERE status BETWEEN 200 AND 299),0)::bigint,COALESCE(sum(samples),0)::bigint FROM telemetry_http_minute WHERE method='POST' AND (route LIKE '%/artifacts' OR route LIKE '%/snapshot')`).Scan(&success, &total); err != nil {
		return err
	}
	fmt.Fprintf(out, "artifact_uploads_successful %d\nartifact_uploads_total %d\n", success, total)
	rows, err = a.pool.Query(ctx, `SELECT indicator,dimension,budget_remaining,status FROM operations_slo`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var indicator, dimension, status string
		var budget *float64
		if err = rows.Scan(&indicator, &dimension, &budget, &status); err != nil {
			rows.Close()
			return err
		}
		if budget != nil {
			fmt.Fprintf(out, "slo_budget_remaining{indicator=%q,dimension=%q} %g\n", indicator, dimension, *budget)
		}
		breached := 0
		if status == "breached" {
			breached = 1
		}
		fmt.Fprintf(out, "slo_breached{indicator=%q,dimension=%q} %d\n", indicator, dimension, breached)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var incidents int
	if err := a.pool.QueryRow(ctx, `SELECT count(*) FROM operations_incidents WHERE resolved_at IS NULL`).Scan(&incidents); err != nil {
		return err
	}
	fmt.Fprintf(out, "p0_incidents_open %d\n", incidents)
	frozen, err := a.releaseFrozen(ctx)
	if err != nil {
		return err
	}
	value := 0
	if frozen {
		value = 1
	}
	fmt.Fprintf(out, "deployment_frozen %d\n", value)
	return nil
}
