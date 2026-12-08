// Package download fetches media over the camera's read-only HTTP file API
// (lighttpd, `GET /v2?storage=N&path=…`), resumably.
//
// Protocol per Osmosis (MIT, Konrad Iturbe), https://github.com/KonradIT/osmosis;
// see THIRD_PARTY_LICENSES and docs/protocol-notes.md §3.
// $NET = reference/osmosis/app/src/main/java/dev/konraditurbe/osmosis/net.
package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"osmo-sync/internal/debuglog"
)

// URLPath is the /v2 address of a file. $SRC/camera/PathAddressing.kt:25 — the path is
// sent as is, unescaped, exactly as the reference does.
func URLPath(storage int, path string) string {
	return fmt.Sprintf("/v2?storage=%d&path=%s", storage, path)
}

// Client talks to the camera's HTTP server. Only GET and HEAD exist here.
type Client struct {
	Base string // http://192.168.2.1
	HTTP *http.Client
	Log  *debuglog.Logger
}

// idleConn fails a read that stalls for longer than timeout (readTimeout 20 s in
// $NET/HttpClient.kt:20).
type idleConn struct {
	net.Conn
	timeout time.Duration
}

func (c idleConn) Read(p []byte) (int, error) {
	c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	return c.Conn.Read(p)
}

// NewClient binds to localIP (our address on the camera AP) when given.
func NewClient(ip, localIP string, log *debuglog.Logger) *Client {
	d := &net.Dialer{Timeout: 5 * time.Second} // connectTimeout, HttpClient.kt:19
	if localIP != "" {
		d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(localIP)}
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return idleConn{c, 20 * time.Second}, nil
		},
		// A cut transfer leaves a socket that must not be reused: Connection: close.
		// HttpClient.kt:110-116.
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 20 * time.Second,
		DisableCompression:    true,
	}
	return &Client{Base: "http://" + ip, HTTP: &http.Client{Transport: tr}, Log: log}
}

func (c *Client) request(ctx context.Context, method, path string, from int64) (*http.Response, error) {
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("download: refusing HTTP %s (read-only)", method)
	}
	if !strings.HasPrefix(path, "/v2?") {
		return nil, fmt.Errorf("download: refusing %q (only /v2 file reads)", path)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if from > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	return c.HTTP.Do(req)
}

// Head returns the Content-Length and status of path; size -1 if not 2xx.
// HttpClient.kt:42-53.
func (c *Client) Head(ctx context.Context, path string) (size int64, status int, err error) {
	resp, err := c.request(ctx, http.MethodHead, path, 0)
	if err != nil {
		c.Log.Eventf("http: HEAD %s -> %v", path, err)
		return -1, 0, err
	}
	resp.Body.Close()
	c.Log.Eventf("http: HEAD %s -> %d len=%s", path, resp.StatusCode, resp.Header.Get("Content-Length"))
	if resp.StatusCode/100 != 2 {
		return -1, resp.StatusCode, nil
	}
	n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	if err != nil {
		return -1, resp.StatusCode, nil
	}
	return n, resp.StatusCode, nil
}

// Outcome of one GET. HttpClient.kt:84-96.
type Outcome int

const (
	Done         Outcome = iota // whole (remaining) body arrived
	Interrupted                 // started, ended early; what arrived is valid
	RangeIgnored                // ranged request answered 200: restart from 0
	Failed                      // no usable response; nothing written
)

func (o Outcome) String() string {
	return [...]string{"done", "interrupted", "range ignored", "failed"}[o]
}

// Get streams path from byte from into w. total is the file's full size from the
// response headers (-1 if unknown). HttpClient.kt:98-141.
func (c *Client) Get(ctx context.Context, path string, w io.Writer, from int64, progress func(written int64)) (out Outcome, total int64, err error) {
	resp, err := c.request(ctx, http.MethodGet, path, from)
	if err != nil {
		c.Log.Eventf("http: GET %s from %d -> %v", path, from, err)
		return Failed, -1, err
	}
	defer resp.Body.Close()
	c.Log.Eventf("http: GET %s from %d -> %d len=%s range=%q", path, from, resp.StatusCode,
		resp.Header.Get("Content-Length"), resp.Header.Get("Content-Range"))
	if resp.StatusCode/100 != 2 {
		return Failed, -1, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	total = -1
	switch {
	case resp.StatusCode == http.StatusPartialContent:
		if cr := resp.Header.Get("Content-Range"); strings.Contains(cr, "/") {
			total, _ = strconv.ParseInt(cr[strings.LastIndexByte(cr, '/')+1:], 10, 64)
		}
	default:
		total = resp.ContentLength
	}
	if from > 0 && resp.StatusCode != http.StatusPartialContent {
		return RangeIgnored, total, nil
	}
	buf := make([]byte, 64<<10)
	written := int64(0)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return Interrupted, total, werr // local disk problem: caller stops
			}
			written += int64(n)
			if progress != nil {
				progress(written)
			}
		}
		if rerr == io.EOF {
			return Done, total, nil
		}
		if rerr != nil {
			if errors.Is(rerr, context.Canceled) || ctx.Err() != nil {
				return Interrupted, total, ctx.Err()
			}
			c.Log.Eventf("http: GET %s interrupted after %d bytes: %v", path, written, rerr)
			return Interrupted, total, nil
		}
	}
}
