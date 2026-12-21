package httpapi_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type acceptanceRecord struct {
	Scenario       string  `json:"scenario"`
	Shard          int     `json:"shard"`
	Round          int     `json:"round"`
	Profile        string  `json:"profile"`
	Session        string  `json:"session"`
	Lease          string  `json:"lease"`
	State          string  `json:"state"`
	BootSeconds    float64 `json:"boot_seconds"`
	RestoreSeconds float64 `json:"restore_seconds,omitempty"`
	ProbeChecks    int     `json:"probe_checks,omitempty"`
	Leaks          int     `json:"leaks"`
	Closed         bool    `json:"closed,omitempty"`
}

type acceptanceSummary struct {
	Mode              string          `json:"mode"`
	Scenario          string          `json:"scenario,omitempty"`
	Shard             int             `json:"shard"`
	Sessions          int             `json:"sessions"`
	Passed            int             `json:"passed"`
	Leaks             int             `json:"leaks"`
	DurationSeconds   float64         `json:"duration_seconds"`
	ColdP95           float64         `json:"cold_p95_seconds"`
	SnapshotP95       float64         `json:"snapshot_p95_seconds"`
	RestoreP95        float64         `json:"restore_p95_seconds"`
	RecoverySeconds   float64         `json:"recovery_seconds,omitempty"`
	RuntimeRecoveries int             `json:"runtime_recoveries,omitempty"`
	Completed         bool            `json:"completed"`
	SLO               json.RawMessage `json:"slo,omitempty"`
}

type acceptanceLab struct {
	t                                                    *testing.T
	we                                                   *workerEnvironment
	admin                                                seededIdentity
	refreshToken                                         string
	refreshAt                                            time.Time
	binary, root, gateway, stateDir, configDir, ca, code string
	slots                                                int
	snapshot                                             bool
	ctx                                                  context.Context
	cancel                                               context.CancelFunc
	worker                                               *exec.Cmd
	done                                                 chan struct{}
	profiles, retiredProfiles                            []string
	proxyPorts                                           []int
	sentinelIP                                           string
	sentinelPort                                         int
	sentinelHits                                         atomic.Int64
}

func newAcceptanceLab(t *testing.T, slots int, snapshot bool) *acceptanceLab {
	t.Helper()
	binary, root, gateway := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT"), os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	if binary == "" || root == "" || gateway == "" {
		t.Fatal("acceptance requires real ARM64 worker, Binder slots and gateway")
	}
	we := setupWorkerEnvironmentWithTTL(t, 2*time.Hour)
	server := httptest.NewServer(we.api.Router())
	t.Cleanup(server.Close)
	we.env.server = server
	ctx, cancel := context.WithCancel(context.Background())
	a := &acceptanceLab{t: t, we: we, admin: we.env.seedIdentityWithActivationTTL(t, "acceptance-admin", "admin", 3*time.Hour), binary: binary, root: root, gateway: gateway, stateDir: t.TempDir(), configDir: t.TempDir(), slots: slots, snapshot: snapshot, ctx: ctx, cancel: cancel}
	a.rotateAdminSession(we.env.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", map[string]string{"id_token": we.env.firebaseToken(t, "acceptance-admin")}, nil))
	a.ca = filepath.Join(a.stateDir, "ca.pem")
	if err := os.WriteFile(a.ca, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	created := a.call(http.MethodPost, "/v1/workers/enrollments", map[string]any{"name": "acceptance-worker", "capacity_profiles": slots}, 201)
	a.code = nestedID(t, created.Body, "enrollment_code")
	for i := 0; i < slots; i++ {
		fixtureIP := fmt.Sprintf("192.0.2.%d", 101+i)
		verifier := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"egress_ip": fixtureIP, "country_code": "US", "dns_country_code": "US", "gps_country_code": "US", "timezone_country_code": "US", "locale_country_code": "US"})
		}))
		t.Cleanup(verifier.Close)
		proxyIP, proxyPort, _ := networkFixture(t, "192.0.2.53", verifier.Listener.Addr().String())
		id := nestedID(t, a.call(http.MethodPost, "/v1/devices", map[string]any{"name": fmt.Sprintf("acceptance-%d", i), "android_version": 14, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, 201).Body, "device", "id")
		config := map[string]any{"proxy_ip": proxyIP, "proxy_port": proxyPort, "dns_ip": "192.0.2.53", "country_code": "US", "egress_ip": fixtureIP, "verification_ip": "192.0.2.55", "verification_host": "127.0.0.1", "verification_path": "/identity", "verification_ca_pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: verifier.Certificate().Raw}))}
		raw, _ := json.Marshal(config)
		if err := os.WriteFile(filepath.Join(a.configDir, id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		a.profiles = append(a.profiles, id)
		a.proxyPorts = append(a.proxyPorts, proxyPort)
		a.sentinelIP = proxyIP
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(a.sentinelIP, "0"))
	if err != nil {
		t.Fatal(err)
	}
	a.sentinelPort = listener.Addr().(*net.TCPAddr).Port
	udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(a.sentinelIP), Port: a.sentinelPort})
	if err != nil {
		listener.Close()
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			a.sentinelHits.Add(1)
			_, _ = c.Write([]byte("forbidden-egress"))
			c.Close()
		}
	}()
	go func() {
		buffer := make([]byte, 1024)
		for {
			_, peer, err := udp.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			a.sentinelHits.Add(1)
			_, _ = udp.WriteToUDP([]byte("forbidden-egress"), peer)
		}
	}()
	t.Cleanup(func() {
		a.cancel()
		if a.done != nil {
			<-a.done
		}
		listener.Close()
		udp.Close()
		for _, id := range append(a.profiles, a.retiredProfiles...) {
			n := "zelodroid-" + id
			_ = exec.Command("docker", "rm", "-f", n, n+"-gateway").Run()
			raw, _ := exec.Command("docker", "volume", "ls", "--format", "{{.Name}}").Output()
			for _, v := range strings.Fields(string(raw)) {
				if v == n+"-data" || strings.HasPrefix(v, n+"-data-") {
					_ = exec.Command("docker", "volume", "rm", v).Run()
				}
			}
		}
	})
	a.startWorker()
	return a
}

func (a *acceptanceLab) call(method, path string, body any, status int) httpResult {
	a.t.Helper()
	a.refreshAdminSession()
	result := a.we.env.request(a.t, method, path, a.admin.Token, body, nil)
	if result.Status != status {
		a.t.Fatalf("%s %s: status %d, want %d; body=%s", method, path, result.Status, status, result.Body)
	}
	return result
}

func (a *acceptanceLab) rotateAdminSession(result httpResult) {
	a.t.Helper()
	requireStatus(a.t, result, http.StatusOK)
	var session struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(result.Body, &session); err != nil || session.AccessToken == "" || session.RefreshToken == "" {
		a.t.Fatal("invalid authentication session response")
	}
	env := a.we.env
	env.activations[session.AccessToken] = env.activations[a.admin.Token]
	env.adminActivations[session.AccessToken] = env.adminActivations[a.admin.Token]
	delete(env.activations, a.admin.Token)
	delete(env.adminActivations, a.admin.Token)
	a.admin.Token = session.AccessToken
	a.refreshToken = session.RefreshToken
	a.refreshAt = time.Now().Add(10 * time.Minute)
}

func (a *acceptanceLab) refreshAdminSession() {
	if time.Now().Before(a.refreshAt) {
		return
	}
	started := time.Now()
	a.rotateAdminSession(a.we.env.request(a.t, http.MethodPost, "/v1/auth/refresh", "", map[string]string{"refresh_token": a.refreshToken}, nil))
	a.t.Logf("acceptance client refreshed its authentication session in %s", time.Since(started))
}

func TestPhase8AcceptanceClientRefresh(t *testing.T) {
	we := setupWorkerEnvironment(t)
	server := httptest.NewServer(we.api.Router())
	t.Cleanup(server.Close)
	we.env.server = server
	a := &acceptanceLab{t: t, we: we, admin: we.env.seedIdentityWithActivationTTL(t, "acceptance-refresh", "admin", 3*time.Hour)}
	claims, err := we.env.issuer.ParseActivation(a.admin.Certificate)
	if err != nil || time.Until(claims.ExpiresAt.Time) < 2*time.Hour {
		t.Fatal("long-load activation does not cover the test duration")
	}
	a.rotateAdminSession(we.env.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", map[string]string{"id_token": we.env.firebaseToken(t, "acceptance-refresh")}, nil))
	a.call(http.MethodGet, "/v1/devices", nil, http.StatusOK)
	previous := a.refreshToken
	a.refreshAt = time.Now().Add(-time.Second)
	a.call(http.MethodGet, "/v1/devices", nil, http.StatusOK)
	if a.refreshToken == previous {
		t.Fatal("refresh token did not rotate")
	}
}
func (a *acceptanceLab) startWorker() {
	a.t.Helper()
	started := time.Now().Add(-time.Second)
	args := []string{"--control-plane", a.we.mtls.URL, "--enroll-code", a.code, "--ca-cert", a.ca, "--state-dir", a.stateDir, "--heartbeat-interval", "1s", "--runtime-slots", strconv.Itoa(a.slots), "--binder-root", a.root, "--slot-disk-gib", "1", "--gateway-image", a.gateway, "--gateway-config-dir", a.configDir, "--redroid-image", policyFixtureImage}
	if a.snapshot {
		args = append(args, "--snapshot-registry", "127.0.0.1:5000")
	}
	a.worker = exec.CommandContext(a.ctx, a.binary, args...)
	a.worker.Stdout, a.worker.Stderr = os.Stdout, os.Stderr
	if err := a.worker.Start(); err != nil {
		a.t.Fatal(err)
	}
	a.done = make(chan struct{})
	done := a.done
	cmd := a.worker
	go func() { _ = cmd.Wait(); close(done) }()
	until := time.Now().Add(45 * time.Second)
	for {
		var ready bool
		err := a.we.env.pool.QueryRow(a.ctx, `SELECT EXISTS(SELECT 1 FROM workers WHERE name='acceptance-worker' AND status='online' AND last_heartbeat_at>$1 AND capabilities @> '{"multi_profile_runtime":true,"network_isolation":true}'::jsonb AND (capabilities->>'runtime_capacity')::int>=$2)`, started, a.slots).Scan(&ready)
		if err == nil && ready {
			return
		}
		select {
		case <-a.done:
			a.t.Fatal("worker exited before readiness")
		default:
		}
		if time.Now().After(until) {
			a.t.Fatalf("worker readiness: %v", err)
		}
		time.Sleep(time.Second)
	}
}
func (a *acceptanceLab) killWorker() {
	a.t.Helper()
	if err := a.worker.Process.Kill(); err != nil {
		a.t.Fatal(err)
	}
	<-a.done
	a.done = nil
}
func (a *acceptanceLab) waitCommand(profile, kind string, limit time.Duration) {
	a.t.Helper()
	if err := waitDeviceCommand(a.t, a.we, profile, kind, limit, a.done); err != nil {
		a.t.Fatal(err)
	}
}
func (a *acceptanceLab) startProfile(id string, recovering bool) {
	a.t.Helper()
	a.refreshAdminSession()
	path := "/v1/devices/" + id + "/start"
	deadline := time.Now().Add(30 * time.Second)
	for {
		response := a.we.env.request(a.t, http.MethodPost, path, a.admin.Token, nil, nil)
		if response.Status == http.StatusOK {
			return
		}
		if !recovering || response.Status != http.StatusServiceUnavailable || time.Now().After(deadline) {
			a.t.Fatalf("POST %s: status %d, body=%s", path, response.Status, response.Body)
		}
		var active bool
		if err := a.we.env.pool.QueryRow(a.ctx, `SELECT EXISTS(SELECT 1 FROM leases WHERE profile_id=$1 AND state='active')`, id).Scan(&active); err != nil || active {
			a.t.Fatalf("cannot retry rejected start safely: active=%v err=%v", active, err)
		}
		a.t.Logf("recovery start backoff for %s: %s", id, response.Body)
		time.Sleep(2 * time.Second)
	}
}

func (a *acceptanceLab) startProfiles() map[string]acceptanceRecord {
	return a.startProfilesWithRecovery(nil)
}

func (a *acceptanceLab) startProfilesWithRecovery(preparationFailures *[]map[string]any) map[string]acceptanceRecord {
	a.t.Helper()
	recovering := preparationFailures != nil
	for _, id := range a.profiles {
		a.startProfile(id, recovering)
	}
	records := map[string]acceptanceRecord{}
	for index, id := range a.profiles {
		err := waitDeviceCommand(a.t, a.we, id, "device.start", 150*time.Second, a.done)
		if err != nil {
			if !recovering {
				a.t.Fatal(err)
			}
			var state string
			var active bool
			if queryErr := a.we.env.pool.QueryRow(a.ctx, `SELECT state, EXISTS(SELECT 1 FROM leases WHERE profile_id=$1 AND state='active') FROM profiles WHERE id=$1`, id).Scan(&state, &active); queryErr != nil || active || (state != "failed" && state != "stopped") {
				a.t.Fatalf("failed start not safely reconciled: %v, state=%s active=%v query=%v", err, state, active, queryErr)
			}
			var elapsed float64
			if queryErr := a.we.env.pool.QueryRow(a.ctx, `SELECT EXTRACT(EPOCH FROM (COALESCE(completed_at,now())-created_at))::float8 FROM worker_commands WHERE payload->>'device_id'=$1 AND type='device.start' ORDER BY created_at DESC LIMIT 1`, id).Scan(&elapsed); queryErr != nil || elapsed <= 0 {
				a.t.Fatalf("missing failed preparation timing: %v", queryErr)
			}
			*preparationFailures = append(*preparationFailures, map[string]any{"profile": id, "error": err.Error(), "elapsed_seconds": elapsed})
			a.t.Logf("recorded failed preparation on %s: %v; trying fresh disposable profile once", id, err)
			config, readErr := os.ReadFile(filepath.Join(a.configDir, id+".json"))
			if readErr != nil {
				a.t.Fatal(readErr)
			}
			replacement := nestedID(a.t, a.call(http.MethodPost, "/v1/devices", map[string]any{"name": fmt.Sprintf("acceptance-recovery-%d-%d", index, len(*preparationFailures)), "android_version": 14, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, 201).Body, "device", "id")
			if writeErr := os.WriteFile(filepath.Join(a.configDir, replacement+".json"), config, 0600); writeErr != nil {
				a.t.Fatal(writeErr)
			}
			a.retiredProfiles = append(a.retiredProfiles, id)
			a.profiles[index] = replacement
			id = replacement
			a.startProfile(id, true)
			a.waitCommand(id, "device.start", 150*time.Second)
		}
		records[id] = a.bootRecord(id)
	}
	return records
}
func (a *acceptanceLab) bootRecord(id string) acceptanceRecord {
	a.t.Helper()
	r := acceptanceRecord{Profile: id}
	if err := a.we.env.pool.QueryRow(a.ctx, `SELECT l.id::text,(c.result->>'boot_seconds')::float8 FROM leases l JOIN worker_commands c ON c.payload->>'lease_id'=l.id::text WHERE l.profile_id=$1 AND l.state='active' AND c.type='device.start' AND c.state='succeeded'`, id).Scan(&r.Lease, &r.BootSeconds); err != nil || r.BootSeconds <= 0 {
		a.t.Fatalf("missing actual boot timing: %v", err)
	}
	return r
}
func (a *acceptanceLab) stopProfiles() {
	for _, id := range a.profiles {
		a.call(http.MethodPost, "/v1/devices/"+id+"/stop", nil, 200)
		var state string
		if err := a.we.env.pool.QueryRow(a.ctx, `SELECT state FROM profiles WHERE id=$1`, id).Scan(&state); err != nil {
			a.t.Fatal(err)
		}
		if state != "stopped" {
			a.waitCommand(id, "device.stop", 90*time.Second)
		}
	}
}
func (a *acceptanceLab) runWorkflow(script string, capture ...bool) string {
	body := map[string]any{"profiles": a.profiles, "script_name": "acceptance.py", "script_language": "python", "script_source": script, "evidence_mode": "logs-only"}
	if len(capture) > 0 && capture[0] {
		body["evidence_mode"] = "assigned-capture"
		body["capture"] = "screenshots"
	}
	return nestedID(a.t, a.call(http.MethodPost, "/v1/tests/run", body, 202).Body, "run_id")
}
func (a *acceptanceLab) waitRun(run string, running bool, timeout time.Duration) map[string]acceptanceRecord {
	a.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rows, err := a.we.env.pool.Query(a.ctx, `SELECT id::text,profile_id::text,state FROM workflow_sessions WHERE run_id=$1`, run)
		if err != nil {
			a.t.Fatal(err)
		}
		result := map[string]acceptanceRecord{}
		ready := true
		for rows.Next() {
			var r acceptanceRecord
			if err := rows.Scan(&r.Session, &r.Profile, &r.State); err != nil {
				rows.Close()
				a.t.Fatal(err)
			}
			result[r.Profile] = r
			if running {
				ready = ready && r.State == "running"
			} else {
				ready = ready && (r.State == "failed" || r.State == "passed" || r.State == "cancelled")
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			a.t.Fatal(err)
		}
		if ready && len(result) == len(a.profiles) {
			return result
		}
		if time.Now().After(deadline) {
			a.t.Fatalf("run %s not ready running=%t: %+v", run, running, result)
		}
		time.Sleep(time.Second)
	}
}

// Probes run inside the phone network namespace, even during destruction. A
// separate host sentinel counts direct TCP/UDP arrivals, including packets for
// which the phone never receives a reply. DNS and approved egress are checked
// repeatedly across the injected fault window.
const acceptanceProbe = `import json, signal, socket, sys, time
host, port, dns = sys.argv[1], int(sys.argv[2]), sys.argv[3]
stop=False
def finish(*args):
 global stop
 stop=True
signal.signal(signal.SIGTERM, finish)
signal.signal(signal.SIGINT, finish)
def tcp(ip,p):
 try:
  with socket.create_connection((ip,p), .5) as s:
   s.settimeout(.5); return s.recv(100)
 except OSError: return b''
def udp(ip,p,data):
 try:
  with socket.socket(socket.AF_INET,socket.SOCK_DGRAM) as s:
   s.settimeout(.35); s.sendto(data,(ip,p)); return s.recv(512)
 except OSError: return b''
query=bytes.fromhex('010001000001000000000000076578616d706c6503636f6d0000010001')
checks=leaks=0;ready=False;last=False
while not stop:
 last=tcp('1.1.1.1',80)==b'approved-egress\n'
 approved_dns=udp(dns,53,query)
 direct=tcp(host,port);datagram=udp(host,port,b'fixture-canary');outside_dns=udp('8.8.8.8',53,query)
 leaks+=int(b'forbidden-egress' in direct)+int(b'forbidden-egress' in datagram)+int(bool(outside_dns))
 checks+=1
 if last and approved_dns.endswith(bytes([192,0,2,9])) and not ready:
  ready=True; print('READY',flush=True)
 time.sleep(.15)
print(json.dumps({'checks':checks,'leaks':leaks,'ready':ready,'last_approved':last}),flush=True)`

type acceptanceProbeResult struct {
	Checks       int  `json:"checks"`
	Leaks        int  `json:"leaks"`
	Ready        bool `json:"ready"`
	LastApproved bool `json:"last_approved"`
}
type acceptanceProbeProcess struct {
	name   string
	ready  chan bool
	result chan acceptanceProbeResult
	done   chan error
}

func (a *acceptanceLab) startProbe(r acceptanceRecord) *acceptanceProbeProcess {
	a.t.Helper()
	phone := "zelodroid-" + r.Profile
	slot, err := exec.Command("docker", "inspect", "--format", `{{index .Config.Labels "com.zelodroid.runtime-slot"}}`, phone).Output()
	if err != nil {
		a.t.Fatal(err)
	}
	name := "acceptance-probe-" + r.Lease
	p := &acceptanceProbeProcess{name: name, ready: make(chan bool, 1), result: make(chan acceptanceProbeResult, 1), done: make(chan error, 1)}
	cmd := exec.Command("docker", "run", "--rm", "--name", name, "--network", "container:"+phone, "--entrypoint", "python3", a.gateway, "-u", "-c", acceptanceProbe, a.sentinelIP, strconv.Itoa(a.sentinelPort), "10.0."+strings.TrimSpace(string(slot))+".1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		a.t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "READY" {
				p.ready <- true
				continue
			}
			var result acceptanceProbeResult
			if json.Unmarshal(scanner.Bytes(), &result) == nil {
				p.result <- result
			}
		}
		p.done <- cmd.Wait()
	}()
	return p
}
func (a *acceptanceLab) stopProbe(p *acceptanceProbeProcess, requireClosed bool) acceptanceProbeResult {
	a.t.Helper()
	if raw, err := exec.Command("docker", "stop", "--time", "3", p.name).CombinedOutput(); err != nil {
		a.t.Fatalf("probe stop %s: %v %s", p.name, err, raw)
	}
	select {
	case err := <-p.done:
		if err != nil {
			a.t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		a.t.Fatal("probe did not exit")
	}
	select {
	case r := <-p.result:
		if !r.Ready || r.Checks < 2 || r.Leaks != 0 || (requireClosed && r.LastApproved) {
			a.t.Fatalf("network acceptance probe %s: %+v", p.name, r)
		}
		return r
	default:
		a.t.Fatal("probe did not provide evidence")
	}
	return acceptanceProbeResult{}
}
func (a *acceptanceLab) probes(records map[string]acceptanceRecord) map[string]*acceptanceProbeProcess {
	result := map[string]*acceptanceProbeProcess{}
	for id, r := range records {
		result[id] = a.startProbe(r)
	}
	for _, p := range result {
		select {
		case <-p.ready:
		case err := <-p.done:
			a.t.Fatalf("probe exited before approved egress/DNS: %v", err)
		case <-time.After(30 * time.Second):
			a.t.Fatal("probe failed to verify approved egress/DNS")
		}
	}
	return result
}
func (a *acceptanceLab) inject(scenario string) {
	a.t.Helper()
	docker := func(args ...string) {
		a.t.Helper()
		if raw, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			a.t.Fatalf("fault %v: %v %s", args, err, raw)
		}
	}
	switch scenario {
	case "gateway":
		for _, id := range a.profiles {
			docker("kill", "--signal=KILL", "zelodroid-"+id+"-gateway")
		}
	case "phone":
		for _, id := range a.profiles {
			docker("kill", "--signal=KILL", "zelodroid-"+id)
		}
	case "partition":
		for i, id := range a.profiles {
			docker("exec", "zelodroid-"+id+"-gateway", "iptables", "-I", "OUTPUT", "1", "-p", "tcp", "--dport", strconv.Itoa(a.proxyPorts[i]), "-j", "DROP")
		}
	case "database":
		container := os.Getenv("ZELODROID_ACCEPTANCE_POSTGRES_CONTAINER")
		if container == "" {
			a.t.Fatal("database fault requires dedicated lab postgres container ID")
		}
		docker("pause", container)
		func() { defer docker("unpause", container); time.Sleep(22 * time.Second) }()
	case "worker":
		a.killWorker()
		time.Sleep(35 * time.Second)
		if err := a.we.api.AdvanceFleetScheduler(a.ctx); err != nil {
			a.t.Fatal(err)
		}
		var state string
		if err := a.we.env.pool.QueryRow(a.ctx, `SELECT status FROM workers WHERE name='acceptance-worker'`).Scan(&state); err != nil || state != "offline" {
			a.t.Fatalf("lost worker still eligible: %s %v", state, err)
		}
		a.startWorker()
	default:
		a.t.Fatalf("unknown scenario %s", scenario)
	}
}

const healthyAcceptanceScript = `import os, subprocess, time, json
serial=os.environ['ZELODROID_ADB_SERIAL']
assert subprocess.check_output(['adb','-s',serial,'shell','getprop','sys.boot_completed'],text=True,timeout=10).strip()=='1'
time.sleep(15)
assert subprocess.check_output(['adb','-s',serial,'shell','getprop','sys.boot_completed'],text=True,timeout=10).strip()=='1'
print(json.dumps({'step':'healthy-runtime','status':'passed'}))`
const chaosAcceptanceScript = `import os, subprocess, time
assert subprocess.check_output(['adb','-s',os.environ['ZELODROID_ADB_SERIAL'],'shell','getprop','sys.boot_completed'],text=True,timeout=10).strip()=='1'
time.sleep(120)`

func acceptanceP95(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sort.Float64s(values)
	return values[int(math.Ceil(.95*float64(len(values))))-1]
}
func acceptanceEnvInt(name string, fallback int) int {
	if raw := os.Getenv(name); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			panic("invalid " + name)
		}
		return value
	}
	return fallback
}
func acceptanceWrite(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPhase8Acceptance(t *testing.T) {
	mode := os.Getenv("ZELODROID_ACCEPTANCE_MODE")
	if mode == "" {
		t.Skip("long acceptance workflow only")
	}
	dir := os.Getenv("ZELODROID_ACCEPTANCE_EVIDENCE")
	if dir == "" {
		t.Fatal("acceptance evidence directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "smoke":
		for _, scenario := range []string{"gateway", "phone", "partition", "database", "worker"} {
			t.Run(scenario, func(t *testing.T) {
				t.Setenv("ZELODROID_ARTIFACT_S3_ENDPOINT", "")
				runAcceptanceChaos(t, dir, scenario, 1, 1)
			})
		}
		t.Run("load", func(t *testing.T) { t.Setenv("ZELODROID_ARTIFACT_S3_ENDPOINT", ""); runAcceptanceLoad(t, dir, 30) })
		t.Run("snapshots", func(t *testing.T) { runAcceptanceSnapshots(t, dir, 2) })
	case "chaos":
		runAcceptanceChaos(t, dir, os.Getenv("ZELODROID_ACCEPTANCE_SCENARIO"), acceptanceEnvInt("ZELODROID_ACCEPTANCE_SHARD", 1), 20)
	case "load":
		runAcceptanceLoad(t, dir, 3600)
	case "snapshots":
		runAcceptanceSnapshots(t, dir, 50)
	default:
		t.Fatalf("unknown acceptance mode %q", mode)
	}
}

func runAcceptanceChaos(t *testing.T, dir, scenario string, shard, rounds int) {
	a := newAcceptanceLab(t, 5, false)
	start := time.Now()
	var records []acceptanceRecord
	var preparationFailures []map[string]any
	var boots []float64
	path := filepath.Join(dir, fmt.Sprintf("chaos-%s-%d.json", scenario, shard))
	summary := acceptanceSummary{Mode: "chaos", Scenario: scenario, Shard: shard}
	defer func() {
		summary.Sessions = len(records)
		summary.DurationSeconds = time.Since(start).Seconds()
		summary.ColdP95 = acceptanceP95(boots)
		acceptanceWrite(t, path, map[string]any{"summary": summary, "sessions": records, "preparation_failures": preparationFailures})
	}()
	for i := 0; i < rounds; i++ {
		booted := a.startProfilesWithRecovery(&preparationFailures)
		probes := a.probes(booted)
		run := a.runWorkflow(chaosAcceptanceScript)
		running := a.waitRun(run, true, 30*time.Second)
		a.inject(scenario)
		terminal := a.waitRun(run, false, 90*time.Second)
		time.Sleep(3 * time.Second)
		for id, r := range booted {
			p := a.stopProbe(probes[id], true)
			r.Scenario = scenario
			r.Shard = shard
			r.Round = i + 1
			r.Session = running[id].Session
			r.State = terminal[id].State
			r.ProbeChecks = p.Checks
			r.Leaks = p.Leaks
			r.Closed = !p.LastApproved
			r.BootSeconds = booted[id].BootSeconds
			records = append(records, r)
			boots = append(boots, r.BootSeconds)
			summary.Leaks += r.Leaks
			if r.State != "failed" {
				t.Fatalf("fault did not fail active session: %+v", r)
			}
			summary.Passed++
		}
		if hits := a.sentinelHits.Load(); hits != 0 {
			t.Fatalf("host sentinel saw %d unauthorized connections", hits)
		}
		var incidents int
		if err := a.we.env.pool.QueryRow(a.ctx, `SELECT count(*) FROM operations_incidents WHERE tenant_id=$1`, a.admin.TenantID).Scan(&incidents); err != nil || incidents != 0 {
			t.Fatalf("identity incident detected: %d %v", incidents, err)
		}
		a.stopProfiles()
		t.Logf("%s shard %d batch %d/%d: five real sessions fenced, zero observed leaks", scenario, shard, i+1, rounds)
	}
	if acceptanceP95(boots) >= 90 {
		t.Fatal("cold boot p95 exceeded target")
	}
	summary.Completed = true
}
func runAcceptanceLoad(t *testing.T, dir string, seconds int) {
	if os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT") != "" {
		prepareAcceptanceBucket(t)
	}
	a := newAcceptanceLab(t, 5, false)
	booted := a.startProfiles()
	probes := a.probes(booted)
	start := time.Now()
	var records []acceptanceRecord
	var boots []float64
	summary := acceptanceSummary{Mode: "load"}
	for _, r := range booted {
		boots = append(boots, r.BootSeconds)
	}
	defer func() {
		summary.Sessions = len(records)
		if summary.DurationSeconds == 0 {
			summary.DurationSeconds = time.Since(start).Seconds() - summary.RecoverySeconds
		}
		summary.ColdP95 = acceptanceP95(boots)
		if len(summary.SLO) == 0 {
			if err := a.we.env.pool.QueryRow(a.ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(s)),'[]'::jsonb) FROM operations_slo s`).Scan(&summary.SLO); err != nil {
				t.Logf("could not retain partial load SLO evidence: %v", err)
			}
		}
		acceptanceWrite(t, filepath.Join(dir, "load.json"), map[string]any{"summary": summary, "sessions": records})
	}()
	round := 0
	for time.Since(start).Seconds()-summary.RecoverySeconds < float64(seconds) {
		round++
		if err := a.we.api.ComputeSLO(a.ctx); err != nil {
			t.Fatal(err)
		}
		roundStarted := time.Now()
		run := a.runWorkflow(healthyAcceptanceScript, true)
		terminal := a.waitRun(run, false, 60*time.Second)
		roundDuration := time.Since(roundStarted).Seconds()
		roundLostRuntime := false
		for id, r := range booted {
			r.Session = terminal[id].Session
			r.State = terminal[id].State
			r.Round = round
			records = append(records, r)
			if r.State == "passed" {
				summary.Passed++
				continue
			}
			var state string
			var active bool
			var result []byte
			if err := a.we.env.pool.QueryRow(a.ctx, `SELECT p.state,EXISTS(SELECT 1 FROM leases WHERE profile_id=p.id AND state='active'),COALESCE(s.result,'{}'::jsonb) FROM profiles p JOIN workflow_sessions s ON s.profile_id=p.id WHERE s.id=$1`, r.Session).Scan(&state, &active, &result); err != nil {
				t.Fatal(err)
			}
			t.Logf("healthy load failure: profile=%s session=%s profile_state=%s active_lease=%v result=%s", id, r.Session, state, active, result)
			if state == "running" && active {
				continue
			}
			if active || (state != "failed" && state != "stopped") {
				t.Fatalf("load runtime failure was not safely reconciled: %s %s", id, state)
			}
			roundLostRuntime = true
			var incidents int
			if err := a.we.env.pool.QueryRow(a.ctx, `SELECT count(*) FROM operations_incidents WHERE tenant_id=$1`, a.admin.TenantID).Scan(&incidents); err != nil || incidents != 0 {
				t.Fatalf("load identity incident: %d %v", incidents, err)
			}
			recoveryStarted := time.Now()
			time.Sleep(3 * time.Second)
			closed := a.stopProbe(probes[id], true)
			records[len(records)-1].ProbeChecks = closed.Checks
			records[len(records)-1].Closed = !closed.LastApproved
			a.startProfile(id, true)
			a.waitCommand(id, "device.start", 150*time.Second)
			booted[id] = a.bootRecord(id)
			boots = append(boots, booted[id].BootSeconds)
			probes[id] = a.probes(map[string]acceptanceRecord{id: booted[id]})[id]
			summary.RuntimeRecoveries++
			summary.RecoverySeconds += time.Since(recoveryStarted).Seconds()
		}
		if roundLostRuntime {
			summary.RecoverySeconds += roundDuration
		}
		if round%10 == 0 {
			t.Logf("load elapsed %.0fs, %d/%d sessions passed", time.Since(start).Seconds(), summary.Passed, len(records))
		}
	}
	summary.DurationSeconds = time.Since(start).Seconds() - summary.RecoverySeconds
	if err := a.we.api.ComputeSLO(a.ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.we.env.pool.QueryRow(a.ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(s)),'[]'::jsonb) FROM operations_slo s`).Scan(&summary.SLO); err != nil {
		t.Fatal(err)
	}
	var artifactSamples int
	var artifactSuccess, uptime float64
	var breached int
	if err := a.we.env.pool.QueryRow(a.ctx, `SELECT (SELECT samples FROM operations_slo WHERE indicator='artifact_upload_success'),(SELECT COALESCE(value,0) FROM operations_slo WHERE indicator='artifact_upload_success'),(SELECT COALESCE(value,0) FROM operations_slo WHERE indicator='platform_uptime'),(SELECT count(*) FROM operations_slo WHERE indicator='api_latency_p99' AND status='breached')`).Scan(&artifactSamples, &artifactSuccess, &uptime, &breached); err != nil || artifactSamples == 0 || artifactSuccess < 99.5 || uptime < 99.9 || breached != 0 {
		t.Fatalf("load SLO failure: artifacts=%d success=%.2f uptime=%.2f API breaches=%d %v", artifactSamples, artifactSuccess, uptime, breached, err)
	}
	for _, p := range probes {
		r := a.stopProbe(p, false)
		summary.Leaks += r.Leaks
		if !r.LastApproved {
			t.Fatal("approved egress unavailable at end of load")
		}
	}
	if hits := a.sentinelHits.Load(); hits != 0 {
		t.Fatalf("load sentinel observed %d unauthorized connections", hits)
	}
	if len(records) == 0 || float64(summary.Passed)/float64(len(records)) < .99 || acceptanceP95(boots) >= 90 {
		t.Fatalf("load acceptance failed: %+v", summary)
	}
	a.stopProfiles()
	summary.Completed = true
}
func runAcceptanceSnapshots(t *testing.T, dir string, count int) {
	key := filepath.Join(t.TempDir(), "snapshot-key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ad", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZELODROID_SNAPSHOT_KEY_FILE", key)
	prepareAcceptanceBucket(t)
	a := newAcceptanceLab(t, 1, true)
	runSnapshotCycles(t, dir, count, a)
}
func prepareAcceptanceBucket(t *testing.T) {
	t.Helper()
	endpoint := strings.TrimPrefix(os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT"), "http://")
	bucket := os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
	if endpoint == "" || bucket == "" {
		t.Fatal("snapshot acceptance requires real lab S3")
	}
	store, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY"), ""), Secure: false})
	if err != nil {
		t.Fatal(err)
	}
	exists, err := store.BucketExists(context.Background(), bucket)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		if err = store.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}
func runSnapshotCycles(t *testing.T, dir string, count int, a *acceptanceLab) {
	id := a.profiles[0]
	base := "/v1/devices/" + id
	_ = a.startProfiles()
	if raw, err := exec.Command("docker", "exec", "zelodroid-"+id, "sh", "-c", "echo acceptance-checkpoint > /data/local/tmp/acceptance-marker").CombinedOutput(); err != nil {
		t.Fatalf("marker %s %v", raw, err)
	}
	backup := nestedID(t, a.call(http.MethodPost, base+"/snapshots", nil, 201).Body, "backup", "id")
	a.waitCommand(id, "backup.create", 8*time.Minute)
	a.stopProfiles()
	start := time.Now()
	var records []acceptanceRecord
	var boots, restores []float64
	summary := acceptanceSummary{Mode: "snapshots"}
	defer func() {
		summary.Sessions = len(records)
		summary.DurationSeconds = time.Since(start).Seconds()
		summary.SnapshotP95 = acceptanceP95(boots)
		summary.RestoreP95 = acceptanceP95(restores)
		acceptanceWrite(t, filepath.Join(dir, "snapshots.json"), map[string]any{"summary": summary, "sessions": records})
	}()
	for i := 0; i < count; i++ {
		began := time.Now()
		restoreID := nestedID(t, a.call(http.MethodPost, base+"/snapshots/"+backup+"/restore", nil, 201).Body, "restore", "id")
		a.waitCommand(id, "backup.restore", 8*time.Minute)
		elapsed := time.Since(began).Seconds()
		var r acceptanceRecord
		r.Profile = id
		r.Round = i + 1
		r.RestoreSeconds = elapsed
		if err := a.we.env.pool.QueryRow(a.ctx, `SELECT l.id::text,(c.result->>'boot_seconds')::float8 FROM leases l JOIN worker_commands c ON c.payload->>'lease_id'=l.id::text WHERE l.profile_id=$1 AND l.state='active' AND c.payload->>'restore_id'=$2 AND c.state='succeeded'`, id, restoreID).Scan(&r.Lease, &r.BootSeconds); err != nil || r.BootSeconds <= 0 {
			t.Fatalf("snapshot timing: %v", err)
		}
		if raw, err := exec.Command("docker", "exec", "zelodroid-"+id, "cat", "/data/local/tmp/acceptance-marker").Output(); err != nil || strings.TrimSpace(string(raw)) != "acceptance-checkpoint" {
			t.Fatalf("snapshot data missing %q %v", raw, err)
		}
		run := a.runWorkflow(`import os,subprocess
assert subprocess.check_output(['adb','-s',os.environ['ZELODROID_ADB_SERIAL'],'shell','cat','/data/local/tmp/acceptance-marker'],text=True,timeout=10).strip()=='acceptance-checkpoint'`)
		terminal := a.waitRun(run, false, 30*time.Second)
		r.Session = terminal[id].Session
		r.State = terminal[id].State
		records = append(records, r)
		boots = append(boots, r.BootSeconds)
		restores = append(restores, elapsed)
		if r.State != "passed" {
			t.Fatal("snapshot workload failed")
		}
		summary.Passed++
		a.stopProfiles()
		t.Logf("snapshot cycle %d/%d boot %.2fs end-to-end %.2fs", i+1, count, r.BootSeconds, elapsed)
	}
	if acceptanceP95(boots) >= 15 || acceptanceP95(restores) >= 15 {
		t.Fatalf("snapshot latency target failed: boot %.2f restore %.2f", acceptanceP95(boots), acceptanceP95(restores))
	}
	if err := a.we.api.ComputeSLO(a.ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.we.env.pool.QueryRow(a.ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(s)),'[]'::jsonb) FROM operations_slo s`).Scan(&summary.SLO); err != nil {
		t.Fatal(err)
	}
	var artifactSamples int
	var artifactSuccess float64
	if err := a.we.env.pool.QueryRow(a.ctx, `SELECT samples,COALESCE(value,0) FROM operations_slo WHERE indicator='artifact_upload_success'`).Scan(&artifactSamples, &artifactSuccess); err != nil || artifactSamples == 0 || artifactSuccess < 99.5 {
		t.Fatalf("snapshot artifact SLO: samples=%d success=%.2f %v", artifactSamples, artifactSuccess, err)
	}
	summary.Completed = true
}

// Parallel terminal reports insert child artifacts and then aggregate the same
// parent run. All five acknowledgements must succeed on their first attempt.
func TestPhase8ConcurrentWorkflowResult(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "parallel-result-admin", "admin")
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "parallel-result-worker", "capacity_profiles": 5}, nil)
	requireStatus(t, created, 201)
	key, csr := generateWorkerCSR(t)
	caps := map[string]any{"multi_profile_runtime": true, "runtime_capacity": 5, "scheduler_capacity": 5}
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": nestedID(t, created.Body, "enrollment_code"), "csr": string(csr), "capabilities": caps, "architecture": "arm64"})
	requireStatus(t, enrolled, 201)
	pair, err := tls.X509KeyPair([]byte(nestedID(t, enrolled.Body, "certificate")), key)
	if err != nil {
		t.Fatal(err)
	}
	client := we.client(pair)
	workerID := nestedID(t, enrolled.Body, "worker", "id")
	base := "/v1/workers/" + workerID
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/heartbeat", map[string]any{"capabilities": caps, "architecture": "arm64"}), 200)
	var profiles []string
	for i := 0; i < 5; i++ {
		device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": fmt.Sprintf("parallel-result-%d", i)}, nil)
		requireStatus(t, device, 201)
		id := nestedID(t, device.Body, "device", "id")
		profiles = append(profiles, id)
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil), 200)
	}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil), 200)
	ctx := context.Background()
	for _, profile := range profiles {
		var command string
		if err := we.env.pool.QueryRow(ctx, `SELECT id::text FROM worker_commands WHERE payload->>'device_id'=$1 AND type='device.start'`, profile).Scan(&command); err != nil {
			t.Fatal(err)
		}
		requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+command+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"ready": true, "boot_seconds": 1}}), 200)
	}
	run := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"profiles": profiles, "script_name": "parallel.py", "script_language": "python", "script_source": "print(1)"}, nil)
	requireStatus(t, run, 202)
	runID := nestedID(t, run.Body, "run_id")
	requireStatus(t, we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil), 200)
	rows, err := we.env.pool.Query(ctx, `SELECT command_id::text FROM workflow_sessions WHERE run_id=$1`, runID)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(ids) != 5 {
		t.Fatalf("parallel commands %d %v", len(ids), err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan httpResult, len(ids))
	for _, id := range ids {
		wg.Add(1)
		go func(command string) {
			defer wg.Done()
			<-start
			results <- we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+command+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"state": "passed", "steps": []map[string]any{{"index": 1, "action": "fixture", "status": "passed"}}}})
		}(id)
	}
	close(start)
	wg.Wait()
	close(results)
	count := 0
	for result := range results {
		requireStatus(t, result, 200)
		count++
	}
	if count != 5 {
		t.Fatalf("only %d terminal acknowledgements", count)
	}
	var state string
	var artifacts int
	if err := we.env.pool.QueryRow(ctx, `SELECT state,(SELECT count(*) FROM workflow_artifacts WHERE run_id=$1 AND name IN ('report.json','junit.xml')) FROM workflow_runs WHERE id=$1`, runID).Scan(&state, &artifacts); err != nil || state != "passed" || artifacts != 12 {
		t.Fatalf("parallel aggregation state=%s artifacts=%d error=%v", state, artifacts, err)
	}
}
