package main

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// Minimal WebSocket framing (RFC 6455), enough for obs-websocket
// ---------------------------------------------------------------------------

const (
	opCont  = 0x0
	opText  = 0x1
	opClose = 0x8
	opPing  = 0x9
	opPong  = 0xA
)

type wsCloseError struct{ Code int }

func (e wsCloseError) Error() string { return fmt.Sprintf("websocket closed (%d)", e.Code) }

func wsAcceptKey(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

func wsWriteFrame(w io.Writer, op byte, payload []byte, mask bool) error {
	var hdr []byte
	hdr = append(hdr, 0x80|op)
	maskBit := byte(0)
	if mask {
		maskBit = 0x80
	}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, maskBit|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, maskBit|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, maskBit|127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	data := payload
	if mask {
		var key [4]byte
		_, _ = rand.Read(key[:])
		hdr = append(hdr, key[:]...)
		data = make([]byte, n)
		for i := range payload {
			data[i] = payload[i] ^ key[i%4]
		}
	}
	_, err := w.Write(append(hdr, data...))
	return err
}

// wsReadFrame reads one frame. It returns the opcode, the fin flag and the payload.
func wsReadFrame(r *bufio.Reader) (byte, bool, []byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, false, nil, err
	}
	fin := h[0]&0x80 != 0
	op := h[0] & 0x0f
	masked := h[1]&0x80 != 0
	n := uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, false, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return 0, false, nil, err
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if n > 64<<20 {
		return 0, false, nil, errors.New("websocket frame too large")
	}
	var key [4]byte
	if masked {
		if _, err := io.ReadFull(r, key[:]); err != nil {
			return 0, false, nil, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, false, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= key[i%4]
		}
	}
	return op, fin, payload, nil
}

type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
}

func wsDial(addr string) (*wsConn, error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	var kb [16]byte
	_, _ = rand.Read(kb[:])
	key := base64.StdEncoding.EncodeToString(kb[:])
	req := "GET / HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\nSec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Protocol: obswebsocket.json\r\n\r\n"
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != wsAcceptKey(key) {
		conn.Close()
		return nil, fmt.Errorf("unexpected handshake response: %s", resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	return &wsConn{conn: conn, br: br}, nil
}

func (c *wsConn) WriteText(b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return wsWriteFrame(c.conn, opText, b, true)
}

// ReadMessage returns the next text message, answering pings along the way.
func (c *wsConn) ReadMessage() ([]byte, error) {
	var msg []byte
	for {
		op, fin, payload, err := wsReadFrame(c.br)
		if err != nil {
			return nil, err
		}
		switch op {
		case opPing:
			c.wmu.Lock()
			_ = wsWriteFrame(c.conn, opPong, payload, true)
			c.wmu.Unlock()
			continue
		case opPong:
			continue
		case opClose:
			code := 1005
			if len(payload) >= 2 {
				code = int(binary.BigEndian.Uint16(payload[:2]))
			}
			return nil, wsCloseError{Code: code}
		case opText, opCont:
			msg = append(msg, payload...)
			if fin {
				return msg, nil
			}
		}
	}
}

func (c *wsConn) Close() { c.conn.Close() }

// ---------------------------------------------------------------------------
// obs-websocket v5 client
// ---------------------------------------------------------------------------

type OBSState int

const (
	OBSConnecting OBSState = iota
	OBSConnected
	OBSUnreachable
	OBSNeedsPassword
	OBSBadPassword
)

func OBSAuthString(password, salt, challenge string) string {
	s := sha256.Sum256([]byte(password + salt))
	secret := base64.StdEncoding.EncodeToString(s[:])
	a := sha256.Sum256([]byte(secret + challenge))
	return base64.StdEncoding.EncodeToString(a[:])
}

type obsMessage struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}

type obsResult struct {
	data json.RawMessage
	err  error
}

type OBSClient struct {
	mu      sync.Mutex
	cfg     OBSConfig
	conn    *wsConn
	state   OBSState
	pending map[string]chan obsResult
	nextID  int
	onState func(OBSState)
	log     *Logger
	wake    chan struct{}
	stopped bool
}

func NewOBSClient(cfg OBSConfig, log *Logger, onState func(OBSState)) *OBSClient {
	return &OBSClient{cfg: cfg, pending: map[string]chan obsResult{}, onState: onState, log: log, wake: make(chan struct{}, 1)}
}

func (c *OBSClient) State() OBSState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *OBSClient) setState(s OBSState) {
	c.mu.Lock()
	changed := c.state != s
	c.state = s
	c.mu.Unlock()
	if changed && c.onState != nil {
		c.onState(s)
	}
}

// Reconfigure applies new connection settings and reconnects.
func (c *OBSClient) Reconfigure(cfg OBSConfig) {
	c.mu.Lock()
	same := c.cfg == cfg
	c.cfg = cfg
	conn := c.conn
	c.mu.Unlock()
	if same {
		return
	}
	if conn != nil {
		conn.Close()
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Wake makes the client try to connect now instead of waiting for its next retry.
func (c *OBSClient) Wake() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *OBSClient) Stop() {
	c.mu.Lock()
	c.stopped = true
	conn := c.conn
	c.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run keeps a connection to OBS open, reconnecting as needed. Call it in a goroutine.
func (c *OBSClient) Run() {
	for {
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		cfg := c.cfg
		c.mu.Unlock()

		wait := c.session(cfg)

		select {
		case <-time.After(wait):
		case <-c.wake:
		}
	}
}

// session runs one connection and returns how long to wait before retrying.
func (c *OBSClient) session(cfg OBSConfig) time.Duration {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	conn, err := wsDial(addr)
	if err != nil {
		if c.State() != OBSUnreachable {
			c.log.Printf("Can't reach OBS at %s. Is OBS open with its WebSocket server enabled?", addr)
		}
		c.setState(OBSUnreachable)
		return 5 * time.Second
	}
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()

	needsPassword := false
	defer func() {
		conn.Close()
		c.mu.Lock()
		c.conn = nil
		for id, ch := range c.pending {
			ch <- obsResult{err: errors.New("disconnected from OBS")}
			delete(c.pending, id)
		}
		c.mu.Unlock()
	}()

	for {
		raw, err := conn.ReadMessage()
		if err != nil {
			var ce wsCloseError
			if errors.As(err, &ce) && ce.Code == 4009 {
				if needsPassword {
					c.setState(OBSNeedsPassword)
				} else {
					c.log.Printf("OBS rejected the WebSocket password.")
					c.setState(OBSBadPassword)
				}
				return 15 * time.Second
			}
			if c.State() == OBSConnected {
				c.log.Printf("Lost connection to OBS. Retrying...")
			}
			c.setState(OBSUnreachable)
			return 5 * time.Second
		}
		var m obsMessage
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Op {
		case 0: // Hello
			var hello struct {
				Authentication *struct {
					Challenge string `json:"challenge"`
					Salt      string `json:"salt"`
				} `json:"authentication"`
			}
			_ = json.Unmarshal(m.D, &hello)
			identify := map[string]any{"rpcVersion": 1, "eventSubscriptions": 0}
			if hello.Authentication != nil {
				if cfg.Password == "" {
					needsPassword = true
				}
				identify["authentication"] = OBSAuthString(cfg.Password, hello.Authentication.Salt, hello.Authentication.Challenge)
			}
			b, _ := json.Marshal(map[string]any{"op": 1, "d": identify})
			if err := conn.WriteText(b); err != nil {
				c.setState(OBSUnreachable)
				return 5 * time.Second
			}
		case 2: // Identified
			c.log.Printf("Connected to OBS.")
			c.setState(OBSConnected)
		case 7: // RequestResponse
			var resp struct {
				RequestID     string `json:"requestId"`
				RequestStatus struct {
					Result  bool   `json:"result"`
					Code    int    `json:"code"`
					Comment string `json:"comment"`
				} `json:"requestStatus"`
				ResponseData json.RawMessage `json:"responseData"`
			}
			if json.Unmarshal(m.D, &resp) != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[resp.RequestID]
			delete(c.pending, resp.RequestID)
			c.mu.Unlock()
			if ch == nil {
				continue
			}
			if resp.RequestStatus.Result {
				ch <- obsResult{data: resp.ResponseData}
			} else {
				msg := resp.RequestStatus.Comment
				if msg == "" {
					msg = fmt.Sprintf("OBS error %d", resp.RequestStatus.Code)
				}
				ch <- obsResult{err: errors.New(msg)}
			}
		}
	}
}

// Request sends a request to OBS and waits for the answer.
func (c *OBSClient) Request(requestType string, data any, out any) error {
	c.mu.Lock()
	if c.state != OBSConnected || c.conn == nil {
		c.mu.Unlock()
		return errors.New("not connected to OBS")
	}
	c.nextID++
	id := strconv.Itoa(c.nextID)
	ch := make(chan obsResult, 1)
	c.pending[id] = ch
	conn := c.conn
	c.mu.Unlock()

	d := map[string]any{"requestType": requestType, "requestId": id}
	if data != nil {
		d["requestData"] = data
	}
	b, _ := json.Marshal(map[string]any{"op": 6, "d": d})
	if err := conn.WriteText(b); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}
	select {
	case r := <-ch:
		if r.err != nil {
			return r.err
		}
		if out != nil && len(r.data) > 0 {
			return json.Unmarshal(r.data, out)
		}
		return nil
	case <-time.After(10 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("OBS did not answer %s", requestType)
	}
}
