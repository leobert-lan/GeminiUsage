// Package qqbot implements a minimal, zero-dependency Tencent QQ Official Bot
// API v2 client (OAuth2 token refresh, REST v2 C2C/Group messaging, and
// RFC 6455 TLS WebSocket Gateway listener).
//
// 本文件仅实现 RFC 6455 客户端握手与文本/控制帧收发，用于直连 QQ 官方网关
// （不引入第三方依赖，保持 hub 在 GOPROXY=off 下零依赖交叉编译至 Jetson ARM64）。
package qqbot

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA

	wsGUID            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxPayloadBytes = 4 << 20 // 4 MiB guard against malformed frames
)

// WSCloseError represents an RFC 6455 close frame sent by the remote gateway
// (e.g. QQ Bot close codes 4004 auth failed, 4009 session timeout).
type WSCloseError struct {
	Code   int
	Reason string
}

func (e *WSCloseError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("websocket closed (%d): %s", e.Code, e.Reason)
	}
	return fmt.Sprintf("websocket closed (%d)", e.Code)
}

type wsConn struct {
	conn net.Conn
	br   *bufio.Reader // Must keep the handshake reader so trailing gateway bytes are never lost.
	wmu  sync.Mutex
	cmu  sync.Mutex
	done bool
}

func dialWS(ctx context.Context, rawURL string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse gateway url: %w", err)
	}

	var useTLS bool
	var defaultPort string
	switch strings.ToLower(u.Scheme) {
	case "wss":
		useTLS = true
		defaultPort = "443"
	case "ws":
		useTLS = false
		defaultPort = "80"
	default:
		return nil, fmt.Errorf("unsupported websocket scheme: %s", u.Scheme)
	}

	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	dialAddr := net.JoinHostPort(host, port)

	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", dialAddr)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", dialAddr, err)
	}

	conn := rawConn
	if useTLS {
		tlsConn := tls.Client(rawConn, &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, fmt.Errorf("tls handshake %s: %w", host, err)
		}
		conn = tlsConn
	}

	// Enforce a bounded deadline for the HTTP Upgrade handshake.
	hsDeadline := time.Now().Add(15 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(hsDeadline) {
		hsDeadline = dl
	}
	_ = conn.SetDeadline(hsDeadline)

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	secKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqPath := u.EscapedPath()
	if reqPath == "" {
		reqPath = "/"
	}
	if u.RawQuery != "" {
		reqPath += "?" + u.RawQuery
	}

	var reqBuf strings.Builder
	reqBuf.WriteString("GET " + reqPath + " HTTP/1.1\r\n")
	reqBuf.WriteString("Host: " + u.Host + "\r\n")
	reqBuf.WriteString("Upgrade: websocket\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Sec-WebSocket-Key: " + secKey + "\r\n")
	reqBuf.WriteString("Sec-WebSocket-Version: 13\r\n")
	reqBuf.WriteString("User-Agent: GeminiUsageHub/1.0\r\n\r\n")

	if _, err := io.WriteString(conn, reqBuf.String()); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write upgrade request: %w", err)
	}

	br := bufio.NewReaderSize(conn, 8192)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read upgrade response: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("websocket upgrade HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		_ = conn.Close()
		return nil, errors.New("missing websocket Upgrade header")
	}

	expectedAccept := computeWSAccept(secKey)
	if got := strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")); got != expectedAccept {
		_ = conn.Close()
		return nil, fmt.Errorf("invalid Sec-WebSocket-Accept: got %q", got)
	}

	_ = conn.SetDeadline(time.Time{})
	return &wsConn{conn: conn, br: br}, nil
}

func computeWSAccept(secKey string) string {
	h := sha1.New()
	_, _ = io.WriteString(h, secKey+wsGUID)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func (c *wsConn) WriteText(payload []byte) error {
	return c.writeFrame(wsOpText, payload)
}

func (c *wsConn) Close() error {
	c.cmu.Lock()
	if c.done {
		c.cmu.Unlock()
		return nil
	}
	c.done = true
	c.cmu.Unlock()

	// Best-effort normal close frame (1000) before tearing down the socket.
	_ = c.writeFrame(wsOpClose, []byte{0x03, 0xE8})
	return c.conn.Close()
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()

	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = c.conn.SetWriteDeadline(time.Time{}) }()

	n := len(payload)
	headerLen := 2 + 4 // 2 base bytes + 4 mask bytes (RFC 6455 requires client masking)
	switch {
	case n <= 125:
	case n <= 65535:
		headerLen += 2
	default:
		headerLen += 8
	}

	frame := make([]byte, headerLen+n)
	frame[0] = 0x80 | (opcode & 0x0F)
	pos := 2
	switch {
	case n <= 125:
		frame[1] = 0x80 | byte(n)
	case n <= 65535:
		frame[1] = 0x80 | 126
		binary.BigEndian.PutUint16(frame[2:4], uint16(n))
		pos = 4
	default:
		frame[1] = 0x80 | 127
		binary.BigEndian.PutUint64(frame[2:10], uint64(n))
		pos = 10
	}

	mask := frame[pos : pos+4]
	if _, err := rand.Read(mask); err != nil {
		return err
	}
	pos += 4

	for i := 0; i < n; i++ {
		frame[pos+i] = payload[i] ^ mask[i&3]
	}

	_, err := c.conn.Write(frame)
	return err
}

// ReadText reads the next complete text/binary WebSocket message, handling
// fragmented frames and automatically replying to server Ping frames.
func (c *wsConn) ReadText() ([]byte, error) {
	var assembled []byte
	inFragment := false

	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}

		switch opcode {
		case wsOpPing:
			_ = c.writeFrame(wsOpPong, payload)
		case wsOpPong:
			continue
		case wsOpClose:
			code := 1005
			reason := ""
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload[:2]))
				if len(payload) > 2 {
					reason = string(payload[2:])
				}
			}
			_ = c.writeFrame(wsOpClose, payload[:minInt(len(payload), 2)])
			return nil, &WSCloseError{Code: code, Reason: reason}
		case wsOpText, wsOpBinary:
			if fin && !inFragment {
				return payload, nil
			}
			assembled = append(assembled[:0], payload...)
			inFragment = !fin
			if fin {
				return assembled, nil
			}
		case wsOpContinuation:
			if !inFragment {
				continue
			}
			if len(assembled)+len(payload) > wsMaxPayloadBytes {
				return nil, errors.New("websocket fragmented message exceeds limit")
			}
			assembled = append(assembled, payload...)
			if fin {
				return assembled, nil
			}
		}
	}
}

func (c *wsConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = (hdr[0] & 0x80) != 0
	opcode = hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > wsMaxPayloadBytes {
		return false, 0, nil, fmt.Errorf("websocket frame too large: %d bytes", length)
	}

	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return false, 0, nil, err
		}
	}

	if length > 0 {
		payload = make([]byte, length)
		if _, err = io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i&3]
			}
		}
	}
	return fin, opcode, payload, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
