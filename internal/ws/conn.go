package ws

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	wsMagicGUID  = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	maxFrameSize = 1 << 20 // 1 MiB 单帧上限（防恶意超大帧）
)

// Conn 纯标准库实现的 RFC 6455 WebSocket 连接
// 兼容 PC/Android/iOS ClientWebSocket、浏览器 WebGL WebSocket 与微信小游戏 wx.connectSocket
type Conn struct {
	netConn net.Conn
	br      *bufio.Reader
	bw      *bufio.Writer
	wmu     sync.Mutex
	closed  bool
	cmu     sync.Mutex
}

// Upgrade 将 HTTP 请求升级为 RFC 6455 WebSocket 连接
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, errors.New("missing Upgrade: websocket header")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key header")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("http.ResponseWriter does not support Hijacker")
	}
	nc, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}

	h := sha1.Sum([]byte(key + wsMagicGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		_ = nc.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		_ = nc.Close()
		return nil, err
	}

	return &Conn{
		netConn: nc,
		br:      rw.Reader,
		bw:      rw.Writer,
	}, nil
}

// ReadText 阻塞读取下一条文本帧（自动响应 Ping 并处理分片与 Close）
func (c *Conn) ReadText() (string, error) {
	var assembled []byte
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return "", err
		}
		switch opcode {
		case 0x8: // Close
			_ = c.WriteControl(0x8, nil)
			return "", io.EOF
		case 0x9: // Ping -> 回复 Pong
			_ = c.WriteControl(0xA, payload)
			continue
		case 0xA: // Pong
			continue
		case 0x1, 0x0: // Text or Continuation
			assembled = append(assembled, payload...)
			if len(assembled) > maxFrameSize {
				return "", errors.New("websocket message too large")
			}
			if fin {
				return string(assembled), nil
			}
		default:
			return "", errors.New("unsupported websocket opcode")
		}
	}
}

func (c *Conn) readFrame() (bool, byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin := (hdr[0] & 0x80) != 0
	opcode := hdr[0] & 0x0F
	masked := (hdr[1] & 0x80) != 0
	length := uint64(hdr[1] & 0x7F)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > maxFrameSize {
		return false, 0, nil, errors.New("websocket frame exceeds max size")
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return fin, opcode, payload, nil
}

// WriteText 发送单帧文本消息（服务端到客户端按 RFC 6455 不加掩码）
func (c *Conn) WriteText(msg string) error {
	return c.writeFrame(0x1, []byte(msg))
}

// WriteControl 发送控制帧（Close/Ping/Pong）
func (c *Conn) WriteControl(opcode byte, payload []byte) error {
	if len(payload) > 125 {
		payload = payload[:125]
	}
	return c.writeFrame(opcode, payload)
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()

	_ = c.netConn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	n := len(payload)
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	hdrLen := 2
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := c.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.bw.Write(payload); err != nil {
			return err
		}
	}
	return c.bw.Flush()
}

func (c *Conn) Close() error {
	c.cmu.Lock()
	if c.closed {
		c.cmu.Unlock()
		return nil
	}
	c.closed = true
	c.cmu.Unlock()
	return c.netConn.Close()
}
