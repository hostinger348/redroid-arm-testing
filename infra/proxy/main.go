// Command zeloproxy is a small forwarding proxy that runs inside the device.
// The framework proxy points at it on 127.0.0.1, and it tunnels every request
// through the profile upstream, adding the credentials that Android's global
// proxy setting cannot carry. Both HTTP CONNECT and SOCKS5 upstreams are
// supported, and a boot self-test writes self_test=ok only when the upstream
// accepted the credentials.
package main

import (
	"bufio"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

type config struct {
	listen string
	typ    string
	host   string
	port   int
	user   string
	pass   string
	probe  string
}

func main() {
	var cfg config
	flag.StringVar(&cfg.listen, "listen", "127.0.0.1:18080", "local listen address")
	flag.StringVar(&cfg.typ, "type", "http", "upstream type: http or socks5")
	flag.StringVar(&cfg.host, "host", "", "upstream host")
	flag.IntVar(&cfg.port, "port", 0, "upstream port")
	flag.StringVar(&cfg.user, "user", "", "upstream username")
	flag.StringVar(&cfg.pass, "pass", "", "upstream password")
	flag.StringVar(&cfg.probe, "probe", "example.com:80", "host:port used by the boot self-test")
	logPath := flag.String("log", "/data/adb/zelodroid/proxy.log", "log file")
	flag.Parse()
	if cfg.host == "" || cfg.port == 0 {
		log.Fatal("upstream host and port are required")
	}

	file, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		log.Fatalf("open log: %v", err)
	}
	log.SetOutput(file)
	log.SetFlags(log.LstdFlags | log.LUTC)
	log.Printf("start type=%s upstream=%s:%d listen=%s probe=%s", cfg.typ, cfg.host, cfg.port, cfg.listen, cfg.probe)

	go selfTest(cfg)

	listener, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	for {
		client, err := listener.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			continue
		}
		go handle(cfg, client)
	}
}

func selfTest(cfg config) {
	for attempt := 1; attempt <= 12; attempt++ {
		err := runSelfTest(cfg)
		if err == nil {
			log.Printf("self_test=ok attempt=%d", attempt)
			return
		}
		log.Printf("self_test=fail attempt=%d error=%v", attempt, err)
		time.Sleep(5 * time.Second)
	}
}

func runSelfTest(cfg config) error {
	conn, err := dialUpstream(cfg, cfg.probe)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	host := cfg.probe
	if index := strings.LastIndex(host, ":"); index > 0 {
		host = host[:index]
	}
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: %s\r\n\r\n", host); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return err
	}
	if strings.Contains(line, "200") || strings.Contains(line, "204") || strings.Contains(line, "301") || strings.Contains(line, "302") {
		return nil
	}
	return fmt.Errorf("unexpected status %q", strings.TrimSpace(line))
}

func handle(cfg config, client net.Conn) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(60 * time.Second))
	reader := bufio.NewReader(client)

	requestLine, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	fields := strings.Fields(requestLine)
	if len(fields) < 3 {
		return
	}
	method, uri, proto := fields[0], fields[1], fields[2]

	headers := make([]string, 0, 8)
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if header == "\r\n" || header == "\n" {
			break
		}
		headers = append(headers, strings.TrimRight(header, "\r\n"))
	}

	if method == "CONNECT" {
		log.Printf("tunnel %s", uri)
		upstream, err := dialUpstream(cfg, uri)
		if err != nil {
			log.Printf("connect %s: %v", uri, err)
			fmt.Fprint(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		defer upstream.Close()
		if _, err := fmt.Fprint(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		pipe(client, reader, upstream)
		return
	}

	targetHost, targetPath := "", uri
	if strings.HasPrefix(uri, "http://") {
		rest := strings.TrimPrefix(uri, "http://")
		if index := strings.IndexByte(rest, '/'); index >= 0 {
			targetHost, targetPath = rest[:index], rest[index:]
		} else {
			targetHost, targetPath = rest, "/"
		}
	} else {
		for _, header := range headers {
			if strings.HasPrefix(strings.ToLower(header), "host:") {
				targetHost = strings.TrimSpace(header[len("host:"):])
			}
		}
	}
	if targetHost == "" {
		fmt.Fprint(client, "HTTP/1.1 400 Bad Request\r\n\r\n")
		return
	}
	if !strings.Contains(targetHost, ":") {
		targetHost += ":80"
	}
	log.Printf("forward %s %s", targetHost, targetPath)

	upstream, err := dialUpstream(cfg, targetHost)
	if err != nil {
		log.Printf("http %s: %v", targetHost, err)
		fmt.Fprint(client, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer upstream.Close()

	fmt.Fprintf(upstream, "%s %s %s\r\n", method, targetPath, proto)
	for _, header := range headers {
		lower := strings.ToLower(header)
		if strings.HasPrefix(lower, "proxy-authorization:") || strings.HasPrefix(lower, "proxy-connection:") {
			continue
		}
		fmt.Fprintf(upstream, "%s\r\n", header)
	}
	fmt.Fprint(upstream, "\r\n")
	if buffered := reader.Buffered(); buffered > 0 {
		if _, err := io.CopyN(upstream, reader, int64(buffered)); err != nil {
			return
		}
	}
	pipe(client, reader, upstream)
}

func dialUpstream(cfg config, target string) (net.Conn, error) {
	address := net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port))
	conn, err := net.DialTimeout("tcp", address, 10*time.Second)
	if err != nil {
		return nil, err
	}
	switch cfg.typ {
	case "http":
		if err := httpConnect(conn, cfg, target); err != nil {
			conn.Close()
			return nil, err
		}
	case "socks5":
		if err := socks5Connect(conn, cfg, target); err != nil {
			conn.Close()
			return nil, err
		}
	default:
		conn.Close()
		return nil, fmt.Errorf("unknown upstream type %q", cfg.typ)
	}
	return conn, nil
}

func httpConnect(conn net.Conn, cfg config, target string) error {
	var request strings.Builder
	fmt.Fprintf(&request, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if cfg.user != "" {
		token := base64.StdEncoding.EncodeToString([]byte(cfg.user + ":" + cfg.pass))
		fmt.Fprintf(&request, "Proxy-Authorization: Basic %s\r\n", token)
	}
	request.WriteString("\r\n")
	if _, err := io.WriteString(conn, request.String()); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.Contains(line, "200") {
		return fmt.Errorf("upstream refused: %s", strings.TrimSpace(line))
	}
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if header == "\r\n" || header == "\n" {
			break
		}
	}
	return nil
}

func socks5Connect(conn net.Conn, cfg config, target string) error {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return err
	}

	methods := []byte{0x00}
	if cfg.user != "" {
		methods = []byte{0x00, 0x02}
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return err
	}
	choice := make([]byte, 2)
	if _, err := io.ReadFull(conn, choice); err != nil {
		return err
	}
	if choice[0] != 0x05 {
		return fmt.Errorf("socks version %d", choice[0])
	}
	switch choice[1] {
	case 0x00:
	case 0x02:
		if cfg.user == "" {
			return fmt.Errorf("socks5 upstream wants authentication")
		}
		user := []byte(cfg.user)
		pass := []byte(cfg.pass)
		auth := []byte{0x01, byte(len(user))}
		auth = append(auth, user...)
		auth = append(auth, byte(len(pass)))
		auth = append(auth, pass...)
		if _, err := conn.Write(auth); err != nil {
			return err
		}
		reply := make([]byte, 2)
		if _, err := io.ReadFull(conn, reply); err != nil {
			return err
		}
		if reply[1] != 0x00 {
			return fmt.Errorf("socks5 authentication rejected")
		}
	case 0xff:
		return fmt.Errorf("socks5 upstream accepted no method")
	default:
		return fmt.Errorf("socks5 method %d", choice[1])
	}

	request := []byte{0x05, 0x01, 0x00}
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			request = append(request, 0x01)
			request = append(request, v4...)
		} else {
			request = append(request, 0x04)
			request = append(request, ip.To16()...)
		}
	} else {
		request = append(request, 0x03, byte(len(host)))
		request = append(request, host...)
	}
	request = append(request, byte(port>>8), byte(port))
	if _, err := conn.Write(request); err != nil {
		return err
	}

	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return err
	}
	if head[1] != 0x00 {
		return fmt.Errorf("socks5 connect failed: %d", head[1])
	}
	switch head[3] {
	case 0x01:
		if _, err := io.ReadFull(conn, make([]byte, 4)); err != nil {
			return err
		}
	case 0x04:
		if _, err := io.ReadFull(conn, make([]byte, 16)); err != nil {
			return err
		}
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, make([]byte, int(length[0]))); err != nil {
			return err
		}
	}
	if _, err := io.ReadFull(conn, make([]byte, 2)); err != nil {
		return err
	}
	return nil
}

func pipe(client net.Conn, clientReader io.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		io.Copy(upstream, clientReader)
		closeWrite(upstream)
		done <- struct{}{}
	}()
	go func() {
		io.Copy(client, upstream)
		closeWrite(client)
		done <- struct{}{}
	}()
	<-done
	<-done
}

func closeWrite(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
}