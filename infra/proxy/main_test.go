package main

import (
	"bufio"
	"encoding/base64"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestHTTPConnectSendsCredentials(t *testing.T) {
	host, port := startHTTPUpstream(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("zelo:zelopass")), "HTTP/1.1 200 Connection Established")
	cfg := config{typ: "http", host: host, port: port, user: "zelo", pass: "zelopass"}
	conn, err := dialUpstream(cfg, "example.com:80")
	if err != nil {
		t.Fatalf("dial with correct credentials: %v", err)
	}
	conn.Close()
}

func TestHTTPConnectRejectsWrongCredentials(t *testing.T) {
	host, port := startHTTPUpstream(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("zelo:zelopass")), "HTTP/1.1 200 Connection Established")
	cfg := config{typ: "http", host: host, port: port, user: "zelo", pass: "wrong"}
	if conn, err := dialUpstream(cfg, "example.com:80"); err == nil {
		conn.Close()
		t.Fatal("a wrong password was accepted")
	}
}

func TestSocks5ConnectWithCredentials(t *testing.T) {
	host, port := startSocks5Upstream(t, "zelo", "zelopass")
	cfg := config{typ: "socks5", host: host, port: port, user: "zelo", pass: "zelopass"}
	conn, err := dialUpstream(cfg, "example.com:80")
	if err != nil {
		t.Fatalf("dial with correct credentials: %v", err)
	}
	conn.Close()
}

func TestSocks5ConnectRejectsWrongCredentials(t *testing.T) {
	host, port := startSocks5Upstream(t, "zelo", "zelopass")
	cfg := config{typ: "socks5", host: host, port: port, user: "zelo", pass: "wrong"}
	if conn, err := dialUpstream(cfg, "example.com:80"); err == nil {
		conn.Close()
		t.Fatal("a wrong password was accepted")
	}
}

func startHTTPUpstream(t *testing.T, wantAuth, status string) (string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(client net.Conn) {
				defer client.Close()
				reader := bufio.NewReader(client)
				if _, err := reader.ReadString('\n'); err != nil {
					return
				}
				auth := ""
				for {
					header, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if header == "\r\n" || header == "\n" {
						break
					}
					if strings.HasPrefix(strings.ToLower(header), "proxy-authorization:") {
						auth = strings.TrimSpace(header[len("proxy-authorization:"):])
					}
				}
				if auth != wantAuth {
					client.Write([]byte("HTTP/1.1 407 Proxy Authentication Required\r\n\r\n"))
					return
				}
				client.Write([]byte(status + "\r\n\r\n"))
				time.Sleep(200 * time.Millisecond)
			}(conn)
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	return "127.0.0.1", address.Port
}

func startSocks5Upstream(t *testing.T, user, pass string) (string, int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(client net.Conn) {
				defer client.Close()
				head := make([]byte, 2)
				if _, err := io.ReadFull(client, head); err != nil {
					return
				}
				methods := make([]byte, int(head[1]))
				if _, err := io.ReadFull(client, methods); err != nil {
					return
				}
				if user == "" {
					client.Write([]byte{0x05, 0x00})
				} else {
					client.Write([]byte{0x05, 0x02})
					version := make([]byte, 2)
					if _, err := io.ReadFull(client, version); err != nil {
						return
					}
					username := make([]byte, int(version[1]))
					if _, err := io.ReadFull(client, username); err != nil {
						return
					}
					length := make([]byte, 1)
					if _, err := io.ReadFull(client, length); err != nil {
						return
					}
					password := make([]byte, int(length[0]))
					if _, err := io.ReadFull(client, password); err != nil {
						return
					}
					if string(username) != user || string(password) != pass {
						client.Write([]byte{0x01, 0x01})
						return
					}
					client.Write([]byte{0x01, 0x00})
				}
				request := make([]byte, 4)
				if _, err := io.ReadFull(client, request); err != nil {
					return
				}
				switch request[3] {
				case 0x01:
					io.ReadFull(client, make([]byte, 4))
				case 0x04:
					io.ReadFull(client, make([]byte, 16))
				case 0x03:
					length := make([]byte, 1)
					if _, err := io.ReadFull(client, length); err != nil {
						return
					}
					io.ReadFull(client, make([]byte, int(length[0])))
				}
				if _, err := io.ReadFull(client, make([]byte, 2)); err != nil {
					return
				}
				client.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
				time.Sleep(200 * time.Millisecond)
			}(conn)
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	return "127.0.0.1", address.Port
}