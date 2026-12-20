package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

type sloResult struct {
	Indicator       string   `json:"indicator"`
	Dimension       string   `json:"dimension"`
	Value           *float64 `json:"value"`
	Target          float64  `json:"target"`
	Samples         int64    `json:"samples"`
	Violations      int64    `json:"violations"`
	BudgetRemaining *float64 `json:"budget_remaining"`
	Status          string   `json:"status"`
}

func evaluateSLO(name, dimension string, value, target float64, samples, violations int64, budget float64, less bool) sloResult {
	r := sloResult{Indicator: name, Dimension: dimension, Target: target, Samples: samples, Violations: violations, Status: "unknown"}
	if samples == 0 {
		return r
	}
	r.Value = &value
	remaining := math.Max(0, 1-float64(violations)/float64(samples)/budget)
	r.BudgetRemaining = &remaining
	r.Status = "healthy"
	thresholdExceeded := less && value >= target
	// The API percentile is an upper bucket bound. A bound of 500ms
	// does not prove a violation; the exact threshold counter does.
	if name == "api_latency_p99" && value == target {
		thresholdExceeded = false
	}
	if thresholdExceeded || (!less && value < target) || remaining <= 0 {
		r.Status = "breached"
	}
	return r
}

func percentageSLO(name string, successful, total int64, target, budget float64) sloResult {
	value := 0.0
	if total > 0 {
		value = float64(successful) * 100 / float64(total)
	}
	return evaluateSLO(name, "", value, target, total, total-successful, budget, false)
}

// MaintainSLO calculates persisted, bounded-window SLIs. Multiple API
// replicas serialize on an advisory transaction lock and deduplicate alerts.
func (a *API) MaintainSLO(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := a.ComputeSLO(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("SLO computation failed", "component", "operations")
		}
		a.deliverOperationsNotifications(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) ComputeSLO(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	ready := a.readinessStatus(probe)
	cancel()
	ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtext('zelodroid-slo'))`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO operations_uptime(minute,ready) VALUES(date_trunc('minute',now()),$1) ON CONFLICT(minute) DO UPDATE SET ready=operations_uptime.ready OR EXCLUDED.ready`, ready); err != nil {
		return err
	}
	var successful, total int64
	results := []sloResult{}
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state='passed'),count(*) FROM workflow_sessions WHERE completed_at>=now()-interval '7 days' AND state IN ('passed','failed','cancelled')`).Scan(&successful, &total); err != nil {
		return err
	}
	results = append(results, percentageSLO("session_success", successful, total, 99, .01))
	for _, boot := range []struct {
		name, kind string
		target     float64
	}{{"snapshot_boot_p95", "backup.restore", 15}, {"cold_boot_p95", "device.start", 90}} {
		var p95 float64
		var total, violations int64
		if err := tx.QueryRow(ctx, `WITH durations AS (SELECT CASE WHEN jsonb_typeof(result->'boot_seconds')='number' THEN (result->>'boot_seconds')::double precision ELSE extract(epoch from (completed_at-dispatched_at))::double precision END AS duration FROM worker_commands WHERE type=$1 AND state='succeeded' AND completed_at>=now()-interval '7 days' AND dispatched_at IS NOT NULL) SELECT COALESCE(percentile_cont(.95) WITHIN GROUP(ORDER BY duration),0),count(*),count(*) FILTER(WHERE duration >= $2) FROM durations`, boot.kind, boot.target).Scan(&p95, &total, &violations); err != nil {
			return err
		}
		results = append(results, evaluateSLO(boot.name, "", p95, boot.target, total, violations, .05, true))
	}
	rows, err := tx.Query(ctx, `SELECT method||' '||route,bucket_ms,sum(samples)::bigint,sum(GREATEST(threshold_violations_500,CASE WHEN bucket_ms=0 OR bucket_ms>500 THEN samples ELSE 0 END))::bigint FROM telemetry_http_minute WHERE minute>=now()-interval '7 days' AND status<>101 AND route NOT LIKE '%/health%' GROUP BY method,route,bucket_ms`)
	if err != nil {
		return err
	}
	type apiDistribution struct {
		counts            map[int]int64
		total, violations int64
	}
	endpoints := map[string]*apiDistribution{}
	for rows.Next() {
		var route string
		var bucket int
		var count, violations int64
		if err := rows.Scan(&route, &bucket, &count, &violations); err != nil {
			rows.Close()
			return err
		}
		if endpoints[route] == nil {
			endpoints[route] = &apiDistribution{counts: map[int]int64{}}
		}
		d := endpoints[route]
		d.counts[bucket] += count
		d.total += count
		d.violations += violations
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for endpoint, d := range endpoints {
		keys := make([]int, 0, len(d.counts))
		for bucket := range d.counts {
			if bucket != 0 {
				keys = append(keys, bucket)
			}
		}
		sort.Ints(keys)
		var cumulative int64
		p99 := 3600001.0
		for _, bucket := range keys {
			cumulative += d.counts[bucket]
			if float64(cumulative) >= .99*float64(d.total) {
				p99 = float64(bucket)
				break
			}
		}
		results = append(results, evaluateSLO("api_latency_p99", endpoint, p99, 500, d.total, d.violations, .01, true))
	}
	if len(endpoints) == 0 {
		results = append(results, evaluateSLO("api_latency_p99", "", 0, 500, 0, 0, .01, true))
	}
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(samples) FILTER(WHERE status BETWEEN 200 AND 299),0)::bigint,COALESCE(sum(samples),0)::bigint FROM telemetry_http_minute WHERE minute>=now()-interval '7 days' AND method='POST' AND (route LIKE '%/artifacts' OR route LIKE '%/snapshot')`).Scan(&successful, &total); err != nil {
		return err
	}
	results = append(results, percentageSLO("artifact_upload_success", successful, total, 99.5, .005))
	if err := tx.QueryRow(ctx, `WITH coverage AS (SELECT GREATEST(date_trunc('month',now()),min(minute)) AS first FROM operations_uptime) SELECT (SELECT count(*) FROM operations_uptime WHERE minute>=coverage.first AND ready),COALESCE((extract(epoch FROM(date_trunc('minute',now())-coverage.first))/60)::bigint+1,0) FROM coverage`).Scan(&successful, &total); err != nil {
		return err
	}
	results = append(results, percentageSLO("platform_uptime", successful, total, 99.9, .001))
	// A previously observed endpoint can age out of the measurement window.
	// Mark its SLI unknown until fresh samples arrive rather than retaining a false current breach.
	if _, err := tx.Exec(ctx, `UPDATE operations_slo SET status='unknown',value=NULL,samples=0,violations=0,budget_remaining=NULL,computed_at=now() WHERE indicator='api_latency_p99'`); err != nil {
		return err
	}
	for _, result := range results {
		if err := storeSLO(ctx, tx, result); err != nil {
			return err
		}
	}
	overdue, err := tx.Query(ctx, `UPDATE operations_incidents SET disclosure_alerted_at=now() WHERE tenant_notified_at IS NULL AND disclosure_alerted_at IS NULL AND detected_at<=now()-interval '24 hours' RETURNING id::text,tenant_id::text`)
	if err != nil {
		return err
	}
	var notices []map[string]any
	for overdue.Next() {
		var id, tenant string
		if err = overdue.Scan(&id, &tenant); err != nil {
			overdue.Close()
			return err
		}
		notices = append(notices, map[string]any{"type": "p0_disclosure_overdue", "incident_id": id, "tenant_id": tenant})
	}
	err = overdue.Err()
	overdue.Close()
	if err != nil {
		return err
	}
	for _, notice := range notices {
		if err := queueOperationsNotice(ctx, tx, notice); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func storeSLO(ctx context.Context, tx pgx.Tx, r sloResult) error {
	if _, err := tx.Exec(ctx, `INSERT INTO operations_slo(indicator,dimension,computed_at,value,target,samples,violations,budget_remaining,status) VALUES($1,$2,now(),$3,$4,$5,$6,$7,$8) ON CONFLICT(indicator,dimension) DO UPDATE SET computed_at=EXCLUDED.computed_at,value=EXCLUDED.value,target=EXCLUDED.target,samples=EXCLUDED.samples,violations=EXCLUDED.violations,budget_remaining=EXCLUDED.budget_remaining,status=EXCLUDED.status`, r.Indicator, r.Dimension, r.Value, r.Target, r.Samples, r.Violations, r.BudgetRemaining, r.Status); err != nil {
		return err
	}
	if r.Status == "breached" {
		changed, err := tx.Exec(ctx, `INSERT INTO operations_alerts(indicator,dimension,opened_at) VALUES($1,$2,now()) ON CONFLICT(indicator,dimension) DO UPDATE SET opened_at=now(),resolved_at=NULL WHERE operations_alerts.resolved_at IS NOT NULL`, r.Indicator, r.Dimension)
		if err != nil {
			return err
		}
		if changed.RowsAffected() > 0 {
			return queueOperationsNotice(ctx, tx, map[string]any{"type": "slo_breached", "slo": r})
		}
	}
	if r.Status == "healthy" {
		_, err := tx.Exec(ctx, `UPDATE operations_alerts SET resolved_at=now() WHERE indicator=$1 AND dimension=$2 AND resolved_at IS NULL`, r.Indicator, r.Dimension)
		return err
	}
	return nil
}

func queueOperationsNotice(ctx context.Context, tx pgx.Tx, notice any) error {
	data, err := json.Marshal(notice)
	if err != nil {
		return fmt.Errorf("encode operations notice: %w", err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO operations_notifications(payload) VALUES($1)`, data)
	return err
}
