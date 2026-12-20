package main

// 极简 WebSocket 客户端 (RFC6455) - 替代 gorilla/websocket
// 握手字节序与 -dialtest 完全一致 (该顺序在音箱上实测获得 101, gorilla 被 WAF 401)
import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"
)

type WSConn struct {
	conn   net.Conn
	br     *bufio.Reader
	wmu    sync.Mutex
	closed bool
}

func wsDial(endpoint string, ua string) (*WSConn, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	var conn net.Conn
	network := "tcp4" // 强制 IPv4, 排除 v6 路径差异
	if u.Scheme == "wss" {
		tc, err := tls.DialWithDialer(&net.Dialer{Timeout: 12 * time.Second}, network, host,
			&tls.Config{ServerName: strings.Split(host, ":")[0]})
		if err != nil {
			return nil, err
		}
		conn = tc
		log.Println("ws tls remote:", tc.RemoteAddr().String())
	} else {
		conn, err = net.DialTimeout(network, host, 12*time.Second)
		if err != nil {
			return nil, err
		}
		log.Println("ws tcp remote:", conn.RemoteAddr().String())
	}
	// 握手 (与 dialtest 成功版本同序)
	key := make([]byte, 16)
	rand.Read(key)
	req := "GET " + u.RequestURI() + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Connection: Upgrade\r\n" +
		"Upgrade: websocket\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: " + base64.StdEncoding.EncodeToString(key) + "\r\n" +
		"User-Agent: " + ua + "\r\n\r\n"
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	// 读响应头
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.Contains(statusLine, "101") {
		// 读出剩余头与body前几百字节便于诊断
		head, _ := io.ReadAll(io.LimitReader(br, 800))
		conn.Close()
		return nil, fmt.Errorf("ws handshake refused: %s | %s", strings.TrimSpace(statusLine), string(head))
	}
	// 吃掉剩余响应头 (到空行)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	conn.SetDeadline(time.Time{}) // 清除读写超时, 后续按需设置
	return &WSConn{conn: conn, br: br}, nil
}

// 读一条文本消息 (自动回 Pong, 忽略非文本帧)
func (c *WSConn) ReadText() ([]byte, error) {
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case 0x1: // text
			// JSON-RPC 消息都在一帧内; 分片则拼接
			if !fin {
				var p2 []byte
				var err2 error
				for !fin {
					fin, _, p2, err2 = c.readFrame()
					if err2 != nil {
						return nil, err2
					}
					payload = append(payload, p2...)
				}
			}
			return payload, nil
		case 0x9: // ping -> pong
			c.writeFrame(0xA, payload)
		case 0xA, 0x8, 0x0:
			// pong/close/continuation(无上下文) 忽略
		default:
			// binary 等忽略
		}
	}
}

func (c *WSConn) WriteText(p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.writeFrame(0x1, p)
}

func (c *WSConn) Close() error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.writeFrame(0x8, nil)
	return c.conn.Close()
}

func (c *WSConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	h := make([]byte, 2)
	if _, err = io.ReadFull(c.br, h); err != nil {
		return
	}
	fin = h[0]&0x80 != 0
	opcode = h[0] & 0x0F
	masked := h[1]&0x80 != 0
	length := uint64(h[1] & 0x7F)
	switch length {
	case 126:
		b := make([]byte, 2)
		if _, err = io.ReadFull(c.br, b); err != nil {
			return
		}
		length = uint64(b[0])<<8 | uint64(b[1])
	case 127:
		b := make([]byte, 8)
		if _, err = io.ReadFull(c.br, b); err != nil {
			return
		}
		for i := 0; i < 8; i++ {
			length = length<<8 | uint64(b[i])
		}
	}
	var mask []byte
	if masked {
		mask = make([]byte, 4)
		if _, err = io.ReadFull(c.br, mask); err != nil {
			return
		}
	}
	if length > 0 {
		payload = make([]byte, length)
		if _, err = io.ReadFull(c.br, payload); err != nil {
			return
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
	}
	return
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	if c.closed {
		return errors.New("ws closed")
	}
	mask := make([]byte, 4)
	rand.Read(mask)
	header := []byte{0x80 | opcode}
	n := len(payload)
	switch {
	case n < 126:
		header = append(header, byte(0x80|n)) // 客户端帧必须带掩码位
	case n < 65536:
		header = append(header, 0x80|126, byte(n>>8), byte(n))
	default:
		header = append(header, 0x80|127,
			byte(n>>56), byte(n>>48), byte(n>>40), byte(n>>32),
			byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	header = append(header, mask...)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	c.conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
	_, err := c.conn.Write(append(header, masked...))
	return err
}
