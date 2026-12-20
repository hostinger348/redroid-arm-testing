package httpapi_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A deterministic SOCKS fixture accepts only the DNS and application canaries.
// No public service or provider credentials are needed to test isolation.
func networkFixture(t *testing.T) (string, int, net.Listener) {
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
				if (destination != "192.0.2.53" || port != 53) && (destination != "1.1.1.1" || port != 80) {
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
	proxyIP, proxyPort, proxy := networkFixture(t)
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
		if time.Now().After(deadline) {
			t.Fatalf("gateway watchdog did not remove cable: %s", out)
		}
		time.Sleep(time.Second)
	}
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+ids[1]+"/screen/frame", admin.Token, nil, nil), 200)
	second := "zelodroid-" + ids[1]
	_ = proxy.Close()
	time.Sleep(5 * time.Second)
	out, err := exec.Command("docker", "run", "--rm", "--network", "container:"+second, "--entrypoint", "python3", image, "-c", `import socket; s=socket.create_connection(('1.1.1.1',80),3); print(s.recv(100).decode())`).CombinedOutput()
	if err == nil && strings.Contains(string(out), "approved-egress") {
		t.Fatal("egress continued after upstream failed")
	}
	t.Log("gateway freeze destroyed only its cable; upstream outage closed approved TCP transport")
}
