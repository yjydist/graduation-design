// Package localhttp provides HTTP transport between services in the same process.
package localhttp

import (
	"context"
	"net"
	"net/http"
)

// Transport serves requests on Handler over a private in-memory connection.
// Each request keeps its caller context and uses the standard HTTP server and
// client framing. No listening socket or shared connection survives the request.
type Transport struct {
	Handler http.Handler
}

func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	server := &http.Server{
		Handler: t.Handler,
		BaseContext: func(net.Listener) context.Context {
			return req.Context()
		},
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			client, peer := net.Pipe()
			listener := &singleConnListener{conn: peer, addr: peer.LocalAddr()}
			go func() {
				// Serve returns net.ErrClosed after accepting the sole connection.
				_ = server.Serve(listener)
			}()
			return client, nil
		},
	}
	local := req.Clone(req.Context())
	local.URL.Scheme = "http"
	resp, err := transport.RoundTrip(local)
	if err != nil {
		return nil, err
	}
	resp.Request = req
	return resp, nil
}

// singleConnListener transfers ownership of one connection to http.Server.
// Closing the listener stops accepts while the server drains that connection.
type singleConnListener struct {
	conn net.Conn
	addr net.Addr
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if l.conn == nil {
		return nil, net.ErrClosed
	}
	conn := l.conn
	l.conn = nil
	return conn, nil
}

func (l *singleConnListener) Close() error {
	if l.conn != nil {
		defer func() { l.conn = nil }()
		return l.conn.Close()
	}
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.addr }
