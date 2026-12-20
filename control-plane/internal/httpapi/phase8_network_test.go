package httpapi_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A deterministic SOCKS fixture accepts only the DNS and application canaries.
// No public service or provider credentials are needed to test isolation.
func networkFixture(t *testing.T, dnsIP string, verifier ...string) (string, int, net.Listener) {
	t.Helper()
	bridge, err := exec.Command("docker", "network", "inspect", "bridge", "--format", "{{(index .IPAM.Config 0).Gateway}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	ip := strings.TrimSpace(string(bridge))
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				greeting := make([]byte, 3)
				if _, err := io.ReadFull(conn, greeting); err != nil {
					return
				}
				if string(greeting) != "\x05\x01\x00" {
					return
				}
				_, _ = conn.Write([]byte{5, 0})
				request := make([]byte, 10)
				if _, err := io.ReadFull(conn, request); err != nil {
					return
				}
				if string(request[:4]) != "\x05\x01\x00\x01" {
					return
				}
				destination := net.IP(request[4:8]).String()
				port := binary.BigEndian.Uint16(request[8:])
				if destination == "192.0.2.55" && port == 443 && len(verifier) == 1 {
					upstream, err := net.DialTimeout("tcp", verifier[0], 3*time.Second)
					if err != nil {
						return
					}
					defer upstream.Close()
					_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
					go func() { _, _ = io.Copy(upstream, conn) }()
					_, _ = io.Copy(conn, upstream)
					return
				}
				if (destination != dnsIP || port != 53) && (destination != "1.1.1.1" || port != 80) {
					_, _ = conn.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0})
					return
				}
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				if port == 80 {
					_, _ = conn.Write([]byte("approved-egress\n"))
					return
				}
				var size uint16
				if binary.Read(conn, binary.BigEndian, &size) != nil || size < 12 {
					return
				}
				query := make([]byte, size)
				if _, err := io.ReadFull(conn, query); err != nil {
					return
				}
				query[2], query[3], query[6], query[7] = 0x81, 0x80, 0, 1
				query = append(query, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 30, 0, 4, 192, 0, 2, 9)
				_ = binary.Write(conn, binary.BigEndian, uint16(len(query)))
				_, _ = conn.Write(query)
			}()
		}
	}()
	return ip, listener.Addr().(*net.TCPAddr).Port, listener
}

func writeGatewayFixture(t *testing.T, dir, id, proxyIP string, proxyPort int) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"proxy_ip": proxyIP, "proxy_port": proxyPort, "dns_ip": "192.0.2.53"})
	if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPhase8NetworkE2E(t *testing.T) {
	binaryPath, root, image := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT"), os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	if binaryPath == "" || root == "" || image == "" {
		t.Skip("real worker and isolated gateway image required")
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "phase8-network-admin", "admin")
	stateDir, configDir := t.TempDir(), t.TempDir()
	ca := filepath.Join(stateDir, "ca.pem")
	if err := os.WriteFile(ca, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	proxyIP, proxyPort, proxy := networkFixture(t, "192.0.2.53")
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "phase8-network-worker", "capacity_profiles": 2}, nil)
	requireStatus(t, created, 201)
	ctx, cancel := context.WithCancel(context.Background())
	worker := exec.CommandContext(ctx, binaryPath, "--control-plane", we.mtls.URL, "--enroll-code", nestedID(t, created.Body, "enrollment_code"), "--ca-cert", ca, "--state-dir", stateDir, "--heartbeat-interval", "1s", "--runtime-slots", "2", "--binder-root", root, "--gateway-image", image, "--gateway-config-dir", configDir, "--slot-disk-gib", "1")
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	if err := worker.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = worker.Wait(); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(30 * time.Second); ; {
		var online int
		if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workers WHERE name='phase8-network-worker' AND status='online' AND capabilities @> '{"network_isolation":true}'::jsonb`).Scan(&online); err != nil {
			t.Fatal(err)
		}
		if online == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("network worker not enrolled")
		}
		time.Sleep(time.Second)
	}
	var ids []string
	for i := 0; i < 2; i++ {
		device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": fmt.Sprintf("network-%d", i), "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
		requireStatus(t, device, 201)
		id := nestedID(t, device.Body, "device", "id")
		ids = append(ids, id)
		config, _ := json.Marshal(map[string]any{"proxy_ip": proxyIP, "proxy_port": proxyPort, "dns_ip": "192.0.2.53"})
		if err := os.WriteFile(filepath.Join(configDir, id+".json"), config, 0600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = exec.Command("docker", "rm", "-f", "zelodroid-"+id+"-gateway", "zelodroid-"+id).Run()
			_ = exec.Command("docker", "volume", "rm", "zelodroid-"+id+"-data").Run()
		})
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil), 200)
	}
	for _, id := range ids {
		if err := waitDeviceCommand(t, we, id, "device.start", 150*time.Second, done); err != nil {
			t.Fatal(err)
		}
		name := "zelodroid-" + id
		out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.NetworkMode}}", name).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "none" {
			t.Fatalf("phone attached to host bridge: %s", out)
		}
		out, err = exec.Command("docker", "exec", name, "ip", "-o", "link", "show").CombinedOutput()
		if err != nil || len(strings.Split(strings.TrimSpace(string(out)), "\n")) != 2 {
			t.Fatalf("unexpected phone interfaces: %s", out)
		}
		requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+id+"/screen/frame", admin.Token, nil, nil), 200)
		out, err = exec.Command("docker", "run", "--rm", "--network", "container:"+name, "--entrypoint", "python3", image, "-c", `import socket; s=socket.create_connection(('1.1.1.1',80),3); print(s.recv(100).decode())`).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "approved-egress") {
			t.Fatalf("approved SOCKS egress unavailable: %v %s", err, out)
		}
		slotOutput, err := exec.Command("docker", "inspect", "--format", `{{index .Config.Labels "com.zelodroid.runtime-slot"}}`, name).Output()
		if err != nil {
			t.Fatal(err)
		}
		gateway := "10.0." + strings.TrimSpace(string(slotOutput)) + ".1"
		out, err = exec.Command("docker", "run", "--rm", "--network", "container:"+name, "--entrypoint", "python3", image, "-c", `import socket,subprocess,sys
gateway=sys.argv[1]
query=bytes.fromhex('010001000001000000000000076578616d706c6503636f6d0000010001')
s=socket.socket(socket.AF_INET,socket.SOCK_DGRAM); s.settimeout(3); s.sendto(query,(gateway,53)); reply=s.recv(512)
assert reply[-4:]==bytes([192,0,2,9]), reply
try:
    s.sendto(query,('8.8.8.8',53)); s.recv(512)
except (TimeoutError,OSError): pass
else: sys.exit('external DNS unexpectedly answered')
ipv6_routes=subprocess.check_output(['ip','-6','route','show'],text=True).strip()
assert not ipv6_routes, ipv6_routes`, gateway).CombinedOutput()
		if err != nil {
			t.Fatalf("DNS/IPv6 isolation: %v %s", err, out)
		}
		t.Logf("profile %s: private namespace, ADB and approved egress passed", id)
	}
	verifyRealPolicyLifecycle(t, we, admin, ids, configDir, proxyIP, proxyPort, done)
	// Freeze one gateway. The host watchdog must remove its veth pair without
	// disrupting the other phone's private management connection.
	first := "zelodroid-" + ids[0]
	if out, err := exec.Command("docker", "kill", "--signal=STOP", first+"-gateway").CombinedOutput(); err != nil {
		t.Fatalf("pause gateway: %s", out)
	}
	for deadline := time.Now().Add(35 * time.Second); ; {
		out, err := exec.Command("docker", "exec", first, "ip", "-o", "link", "show").CombinedOutput()
		if err == nil && len(strings.Split(strings.TrimSpace(string(out)), "\n")) == 1 {
			break
		}
		if err != nil {
			inventory, listErr := exec.Command("docker", "ps", "-a", "--filter", "name=^/"+first+"$", "--format", "{{.Names}}").Output()
			if listErr == nil && strings.TrimSpace(string(inventory)) == "" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("gateway watchdog did not remove cable: %s", out)
		}
		time.Sleep(time.Second)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		result := we.env.request(t, http.MethodGet, "/v1/devices/"+ids[0], admin.Token, nil, nil)
		requireStatus(t, result, 200)
		if nestedID(t, result.Body, "device", "state") == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("watchdog failure was not reported: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	var active int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM leases WHERE profile_id=$1 AND state='active'`, ids[0]).Scan(&active); err != nil || active != 0 {
		t.Fatalf("watchdog retained lease: %d %v", active, err)
	}
	t.Log("watchdog confirmed teardown, marked the profile failed and released its lease")
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+ids[1]+"/screen/frame", admin.Token, nil, nil), 200)
	// Confirm a rolling session can recover once onto a fresh private runtime
	// and a different approved fixture proxy and DNS assignment.
	var wrongCountry atomic.Bool
	var verifierChecks atomic.Int32
	verifier := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifierChecks.Add(1)
		country := "US"
		if wrongCountry.Load() {
			country = "GB"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"egress_ip": "192.0.2.102", "country_code": country, "dns_country_code": country})
	}))
	t.Cleanup(verifier.Close)
	verifierCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: verifier.Certificate().Raw}))
	alternateIP, alternatePort, _ := networkFixture(t, "192.0.2.54", verifier.Listener.Addr().String())
	identity := map[string]any{"device": map[string]any{"build_type": "user", "build_tags": "release-keys"}, "locale": map[string]any{"region": "US", "timezone": "America/New_York"}, "location": map[string]any{"country_code": "US", "latitude": 40.7, "longitude": -74.0}, "network": map[string]any{"proxy": map[string]any{"country_code": "US"}}}
	device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "recovery-profile", "identity": identity, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	recoveryID := nestedID(t, device.Body, "device", "id")
	recoveryName := "zelodroid-" + recoveryID
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", recoveryName+"-gateway", recoveryName).Run()
		_ = exec.Command("docker", "volume", "rm", recoveryName+"-data").Run()
	})
	for _, setting := range []struct {
		suffix, ip, dns, egress string
		port                    int
	}{{".json", proxyIP, "192.0.2.53", "192.0.2.101", proxyPort}, {".retry.json", alternateIP, "192.0.2.54", "192.0.2.102", alternatePort}} {
		config := map[string]any{"proxy_ip": setting.ip, "proxy_port": setting.port, "dns_ip": setting.dns, "country_code": "US", "egress_ip": setting.egress}
		if setting.suffix == ".retry.json" {
			config["verification_ip"], config["verification_host"], config["verification_path"], config["verification_ca_pem"] = "192.0.2.55", "127.0.0.1", "/identity", verifierCA
		}
		data, _ := json.Marshal(config)
		if err := os.WriteFile(filepath.Join(configDir, recoveryID+setting.suffix), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := `import json, os, subprocess, time
serial=os.environ['ZELODROID_ADB_SERIAL']
def adb(*args): return subprocess.check_output(['adb','-s',serial,*args],text=True,timeout=10).strip()
assert adb('shell','getprop','sys.boot_completed')=='1'
assert adb('shell','test -f /data/local/tmp/recovery-attempt-marker && echo present || echo fresh')=='fresh'
adb('shell','touch /data/local/tmp/recovery-attempt-marker')
time.sleep(45)
print(json.dumps({'step':'fresh-runtime','status':'passed'}))`
	queued := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"rolling": true, "parallel": 1, "warm_pool": 0, "profiles": []string{recoveryID}, "script_name": "retry.py", "script_language": "python", "script_source": source}, nil)
	requireStatus(t, queued, 202)
	runID := nestedID(t, queued.Body, "run_id")
	faultInjected, alternateSeen := false, false
	for deadline := time.Now().Add(4 * time.Minute); ; {
		if err := we.api.AdvanceFleetScheduler(ctx); err != nil {
			t.Fatal(err)
		}
		var attempt int
		var state string
		if err := we.env.pool.QueryRow(ctx, `SELECT attempt_number,state FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&attempt, &state); err != nil {
			t.Fatal(err)
		}
		if attempt == 1 && state == "running" && !faultInjected {
			if exec.Command("docker", "exec", recoveryName, "test", "-f", "/data/local/tmp/recovery-attempt-marker").Run() == nil {
				if out, err := exec.Command("docker", "kill", "--signal=STOP", recoveryName+"-gateway").CombinedOutput(); err != nil {
					t.Fatalf("recovery gateway freeze: %s", out)
				}
				faultInjected = true
			}
		}
		if attempt == 2 && state == "running" && !alternateSeen {
			out, err := exec.Command("docker", "inspect", "--format", "{{range .Mounts}}{{.Source}}{{end}}", recoveryName+"-gateway").Output()
			if err == nil && strings.Contains(string(out), recoveryID+".retry.json") {
				alternateSeen = true
			}
		}
		result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
		requireStatus(t, result, 200)
		if decodeBody(t, result.Body)["state"] == "passed" {
			break
		}
		if decodeBody(t, result.Body)["state"] == "failed" || time.Now().After(deadline) {
			t.Fatalf("retry run failed: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	if !faultInjected || !alternateSeen || verifierChecks.Load() == 0 {
		t.Fatal("retry did not use the approved alternate gateway")
	}
	var attempts, reports, leases int
	if err := we.env.pool.QueryRow(ctx, `SELECT (SELECT attempt_number FROM workflow_sessions WHERE run_id=$1),(SELECT count(*) FROM workflow_artifacts WHERE run_id=$1 AND session_id IS NOT NULL AND name='report.json'),(SELECT count(*) FROM leases WHERE profile_id=$2 AND state='active')`, runID, recoveryID).Scan(&attempts, &reports, &leases); err != nil || attempts != 2 || reports != 2 || leases != 0 {
		t.Fatalf("retry evidence or lease accounting: %d %d %d %v", attempts, reports, leases, err)
	}
	t.Log("rolling session recovered once with a fresh volume, separate gateway, alternate DNS, HTTPS-verified egress country and preserved two attempt reports")
	// A normal assertion failure is terminal even when an alternate is ready.
	assertion := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"rolling": true, "parallel": 1, "warm_pool": 0, "profiles": []string{recoveryID}, "script_name": "assertion.py", "script_language": "python", "script_source": "raise AssertionError('intentional fixture failure')"}, nil)
	requireStatus(t, assertion, 202)
	assertionID := nestedID(t, assertion.Body, "run_id")
	for deadline := time.Now().Add(90 * time.Second); ; {
		if err := we.api.AdvanceFleetScheduler(ctx); err != nil {
			t.Fatal(err)
		}
		result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+assertionID+"/results", admin.Token, nil, nil)
		if decodeBody(t, result.Body)["state"] == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("assertion did not terminate: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	if err := we.env.pool.QueryRow(ctx, `SELECT attempt_number FROM workflow_sessions WHERE run_id=$1`, assertionID).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("assertion failure retried: %d %v", attempts, err)
	}
	t.Log("assertion failure remained terminal on attempt one")
	// Direct sessions also receive one recoverable attempt. Reject a verified
	// egress-country mismatch, then prove that no third attempt is scheduled.
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+recoveryID+"/start", admin.Token, nil, nil), 200)
	if err := waitDeviceCommand(t, we, recoveryID, "device.start", 150*time.Second, done); err != nil {
		t.Fatal(err)
	}
	direct := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"profiles": []string{recoveryID}, "script_name": "direct.py", "script_language": "python", "script_source": "import time\ntime.sleep(45)\nprint('done')"}, nil)
	requireStatus(t, direct, 202)
	directID := nestedID(t, direct.Body, "run_id")
	wrongCountry.Store(true)
	checksBefore := verifierChecks.Load()
	directFault := false
	for deadline := time.Now().Add(3 * time.Minute); ; {
		if err := we.api.AdvanceFleetScheduler(ctx); err != nil {
			t.Fatal(err)
		}
		var state string
		if err := we.env.pool.QueryRow(ctx, `SELECT state,attempt_number FROM workflow_sessions WHERE run_id=$1`, directID).Scan(&state, &attempts); err != nil {
			t.Fatal(err)
		}
		if state == "running" && attempts == 1 && !directFault {
			if out, err := exec.Command("docker", "kill", "--signal=STOP", recoveryName+"-gateway").CombinedOutput(); err != nil {
				t.Fatalf("direct gateway freeze: %s", out)
			}
			directFault = true
		}
		result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+directID+"/results", admin.Token, nil, nil)
		if decodeBody(t, result.Body)["state"] == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("direct retry did not reach terminal failure: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	var failureReason string
	if err := we.env.pool.QueryRow(ctx, `SELECT attempt_number,result->>'failure_reason' FROM workflow_sessions WHERE run_id=$1`, directID).Scan(&attempts, &failureReason); err != nil || attempts != 2 || failureReason != "failed_after_retry" || !directFault || verifierChecks.Load() <= checksBefore {
		t.Fatalf("direct retry geo rejection: attempts=%d reason=%s verifier=%d error=%v", attempts, failureReason, verifierChecks.Load(), err)
	}
	wrongCountry.Store(false)
	t.Log("direct session retried once; HTTPS-observed country mismatch failed closed and prevented a third attempt")
	// A crashed phone must remove its gateway and release only that lease.
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/start", admin.Token, nil, nil), 200)
	if err := waitDeviceCommand(t, we, ids[0], "device.start", 150*time.Second, done); err != nil {
		t.Fatal(err)
	}
	// Restart the enrolled agent without changing its persisted identity or
	// watch journals. The existing profile must remain manageable.
	if err := worker.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-done
	worker = exec.CommandContext(ctx, binaryPath, worker.Args[1:]...)
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	done = make(chan struct{})
	go func(process *exec.Cmd, finished chan struct{}) { _ = process.Wait(); close(finished) }(worker, done)
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+ids[1]+"/screen/frame", admin.Token, nil, nil), 200)
	if out, err := exec.Command("docker", "kill", first).CombinedOutput(); err != nil {
		t.Fatalf("phone crash: %s", out)
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		result := we.env.request(t, http.MethodGet, "/v1/devices/"+ids[0], admin.Token, nil, nil)
		out, err := exec.Command("docker", "ps", "-a", "--filter", "name=^/"+first+"-gateway$", "--format", "{{.Names}}").Output()
		if nestedID(t, result.Body, "device", "state") == "failed" && err == nil && strings.TrimSpace(string(out)) == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("crashed phone or gateway remained: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	t.Log("after worker restart, phone crash destroyed its gateway and transitioned the correct profile to failed")
	// A running verifier mismatch must become a P0, distinct from the earlier
	// rejected startup. The same observed address must then be quarantined.
	p0Device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "P0 running fixture", "identity": identity, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, p0Device, 201)
	p0ID := nestedID(t, p0Device.Body, "device", "id")
	p0Config, _ := json.Marshal(map[string]any{"proxy_ip": alternateIP, "proxy_port": alternatePort, "dns_ip": "192.0.2.54", "country_code": "US", "egress_ip": "192.0.2.102", "verification_ip": "192.0.2.55", "verification_host": "127.0.0.1", "verification_path": "/identity", "verification_ca_pem": verifierCA})
	if err := os.WriteFile(filepath.Join(configDir, p0ID+".json"), p0Config, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "zelodroid-"+p0ID+"-gateway", "zelodroid-"+p0ID).Run()
		_ = exec.Command("docker", "volume", "rm", "zelodroid-"+p0ID+"-data").Run()
	})
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+p0ID+"/start", admin.Token, nil, nil), 200)
	if err := waitDeviceCommand(t, we, p0ID, "device.start", 150*time.Second, done); err != nil {
		t.Fatal(err)
	}
	p0Run := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"profiles": []string{p0ID}, "script_name": "p0.py", "script_language": "python", "script_source": "import time\ntime.sleep(60)"}, nil)
	requireStatus(t, p0Run, 202)
	p0RunID := nestedID(t, p0Run.Body, "run_id")
	for deadline := time.Now().Add(15 * time.Second); ; {
		var state string
		if err := we.env.pool.QueryRow(ctx, `SELECT state FROM workflow_sessions WHERE run_id=$1`, p0RunID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("P0 script did not start")
		}
		time.Sleep(time.Second)
	}
	wrongCountry.Store(true)
	for deadline := time.Now().Add(45 * time.Second); ; {
		var state string
		var failure *string
		if err := we.env.pool.QueryRow(ctx, `SELECT state,result->>'failure_reason' FROM workflow_sessions WHERE run_id=$1`, p0RunID).Scan(&state, &failure); err != nil {
			t.Fatal(err)
		}
		if state == "failed" && failure != nil && *failure == "failed_identity_leak" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running identity mismatch did not become P0: %s %v", state, failure)
		}
		time.Sleep(time.Second)
	}
	wrongCountry.Store(false)
	var incidents, quarantined int
	if err := we.env.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM operations_incidents WHERE profile_id=$1 AND resolved_at IS NULL),(SELECT count(*) FROM operations_quarantine WHERE egress_ip='192.0.2.102' AND expires_at>now()+interval '23 hours')`, p0ID).Scan(&incidents, &quarantined); err != nil || incidents != 1 || quarantined != 1 {
		t.Fatalf("P0 or quarantine absent %d %d %v", incidents, quarantined, err)
	}
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+p0ID+"/start", admin.Token, nil, nil), 200)
	for deadline := time.Now().Add(25 * time.Second); ; {
		result := we.env.request(t, http.MethodGet, "/v1/devices/"+p0ID, admin.Token, nil, nil)
		if nestedID(t, result.Body, "device", "state") == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("quarantined egress was not rejected: %s", result.Body)
		}
		time.Sleep(time.Second)
	}
	t.Log("live HTTPS identity mismatch raised P0, failed the session, quarantined egress for 24 hours and rejected reuse")
	second := "zelodroid-" + ids[1]
	_ = proxy.Close()
	time.Sleep(5 * time.Second)
	out, err := exec.Command("docker", "run", "--rm", "--network", "container:"+second, "--entrypoint", "python3", image, "-c", `import socket; s=socket.create_connection(('1.1.1.1',80),3); print(s.recv(100).decode())`).CombinedOutput()
	if err == nil && strings.Contains(string(out), "approved-egress") {
		t.Fatal("egress continued after upstream failed")
	}
	t.Log("gateway freeze destroyed only its cable; upstream outage closed approved TCP transport")
}
