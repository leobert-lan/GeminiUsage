package flowcdp

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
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
	wsOpContinuation  = 0x0
	wsOpText          = 0x1
	wsOpBinary        = 0x2
	wsOpClose         = 0x8
	wsOpPing          = 0x9
	wsOpPong          = 0xA
	wsGUID            = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	wsMaxPayloadBytes = 4 << 20
)

type cdpWS struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
	cmu  sync.Mutex
	done bool
}

// dialLocalWS connects to Chrome's loopback DevTools WebSocket (`ws://127.0.0.1:<port>/devtools/...`)
// using pure Go standard library without external dependencies.
func dialLocalWS(ctx context.Context, rawURL string) (*cdpWS, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse cdp ws url: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "ws") {
		return nil, fmt.Errorf("unsupported cdp ws scheme: %s", u.Scheme)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "80"
	}

	dialer := &net.Dialer{Timeout: 8 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("dial cdp ws: %w", err)
	}

	dl := time.Now().Add(8 * time.Second)
	if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(dl) {
		dl = ctxDL
	}
	_ = conn.SetDeadline(dl)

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

	var req strings.Builder
	req.WriteString("GET " + reqPath + " HTTP/1.1\r\n")
	req.WriteString("Host: " + u.Host + "\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Key: " + secKey + "\r\n")
	req.WriteString("Sec-WebSocket-Version: 13\r\n\r\n")

	if _, err := io.WriteString(conn, req.String()); err != nil {
		_ = conn.Close()
		return nil, err
	}

	br := bufio.NewReaderSize(conn, 8192)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("cdp ws upgrade HTTP %d", resp.StatusCode)
	}
	h := sha1.New()
	_, _ = io.WriteString(h, secKey+wsGUID)
	expected := base64.StdEncoding.EncodeToString(h.Sum(nil))
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != expected {
		_ = conn.Close()
		return nil, errors.New("invalid cdp Sec-WebSocket-Accept")
	}

	_ = conn.SetDeadline(time.Time{})
	return &cdpWS{conn: conn, br: br}, nil
}

func (c *cdpWS) WriteText(ctx context.Context, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetWriteDeadline(dl)
	} else {
		_ = c.conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
	}
	defer func() { _ = c.conn.SetWriteDeadline(time.Time{}) }()
	return c.writeFrameLocked(wsOpText, payload)
}

func (c *cdpWS) ReadText(ctx context.Context) ([]byte, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = c.conn.SetReadDeadline(dl)
	} else {
		_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	}
	defer func() { _ = c.conn.SetReadDeadline(time.Time{}) }()

	var assembled []byte
	inFragment := false
	for {
		fin, op, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch op {
		case wsOpPing:
			c.wmu.Lock()
			_ = c.writeFrameLocked(wsOpPong, payload)
			c.wmu.Unlock()
		case wsOpPong:
			continue
		case wsOpClose:
			return nil, io.EOF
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
				return nil, errors.New("cdp websocket frame too large")
			}
			assembled = append(assembled, payload...)
			if fin {
				return assembled, nil
			}
		}
	}
}

func (c *cdpWS) Close() error {
	c.cmu.Lock()
	if c.done {
		c.cmu.Unlock()
		return nil
	}
	c.done = true
	c.cmu.Unlock()

	c.wmu.Lock()
	_ = c.writeFrameLocked(wsOpClose, []byte{0x03, 0xE8})
	c.wmu.Unlock()
	return c.conn.Close()
}

func (c *cdpWS) writeFrameLocked(op byte, payload []byte) error {
	n := len(payload)
	hdrLen := 2 + 4
	switch {
	case n <= 125:
	case n <= 65535:
		hdrLen += 2
	default:
		hdrLen += 8
	}
	frame := make([]byte, hdrLen+n)
	frame[0] = 0x80 | (op & 0x0F)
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

func (c *cdpWS) readFrame() (fin bool, op byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = (hdr[0] & 0x80) != 0
	op = hdr[0] & 0x0F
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
		return false, 0, nil, errors.New("cdp frame exceeds 4 MiB")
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
	return fin, op, payload, nil
}
